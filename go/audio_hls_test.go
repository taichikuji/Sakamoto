//go:build voicesmoke

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHLSMasterAndLiveWindowProduceUninterruptedOpus(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	audio, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-stream_loop", "20", "-i", "test-chime.wav", "-t", "4", "-c:a", "aac", "-f", "mpegts", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	split := len(audio) / 376 * 188
	var polls, first atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/whole":
			w.Write(audio)
		case "/station":
			http.Redirect(w, r, "/live/master", http.StatusFound)
		case "/live/master":
			io.WriteString(w, "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",URI=\"audio\"\n#EXT-X-STREAM-INF:BANDWIDTH=400000,AUDIO=\"a\"\nvideo\n")
		case "/live/audio":
			io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:42\n#EXTINF:1,\nfirst.ts\n")
			if polls.Add(1) > 1 {
				io.WriteString(w, "#EXTINF:1,\nsecond.ts\n#EXT-X-ENDLIST\n")
			}
		case "/live/first.ts":
			first.Add(1)
			w.Write(audio[:split])
		case "/live/second.ts":
			w.Write(audio[split:])
		default:
			t.Errorf("unexpected HLS request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	want, err := readStreamTestFrames(ctx, server.Client(), server.URL+"/whole", false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := readStreamTestFrames(ctx, server.Client(), server.URL+"/station", false)
	if err != nil || len(got) < 190 || !reflect.DeepEqual(got, want) || first.Load() != 1 || polls.Load() != 2 {
		t.Fatalf("got %d packets, expected %d; first=%d polls=%d err=%v", len(got), len(want), first.Load(), polls.Load(), err)
	}
	t.Logf("%d Opus packets identical across live window refresh", len(got))
}

func TestHLSRejectsUnsafeOrUnsupportedReferences(t *testing.T) {
	for _, line := range []string{
		"file:///tmp/test.ts",
		"https://name@example.com/test",
		"#EXT-X-KEY:METHOD=AES-128,URI=\"key\"\nsegment",
		`#EXT-X-KEY:METHOD=AES-128,URI="file:///key"
segment`,
		`#EXT-X-KEY:METHOD=AES-128,URI="key",KEYFORMAT="other"
segment`,
		`#EXT-X-KEY:METHOD=SAMPLE-AES,URI="key"
segment`,
		`#EXT-X-KEY:METHOD=AES-128,URI="key",IV=0xzz
segment`,
		`#EXT-X-KEY:METHOD=AES-128,URI="key"
#EXT-X-MAP:URI="init"
segment`,
		"#EXT-X-BYTERANGE:80\nsegment",
		"#EXT-X-STREAM-INF:BANDWIDTH=1000\n/recursive",
		strings.Repeat("x", 2<<20),
	} {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			io.WriteString(w, "#EXTM3U\n"+line+"\n#EXT-X-ENDLIST\n")
		}))
		source, err := openAudioSource(t.Context(), server.Client(), server.URL)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.ReadAll(audioInput(source, false))
		source.Close()
		server.Close()
		if err == nil || calls.Load() > 2 {
			t.Errorf("invalid playlist was accepted or looped: %.40s calls=%d err=%v", line, calls.Load(), err)
		}
	}
}

func TestHLSInitAndCancellationDuringRefresh(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:60\n#EXT-X-MAP:URI=\"init\"\n#EXTINF:60,\npart\n")
		default:
			io.WriteString(w, r.URL.Path)
		}
	}))
	defer server.Close()
	source, err := openAudioSource(t.Context(), server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	stream := audioInput(source, false)
	data := make([]byte, len("/init/part"))
	if _, err := io.ReadFull(stream, data); err != nil || string(data) != "/init/part" {
		t.Fatalf("initialization data=%q err=%v", data, err)
	}
	done := make(chan error, 1)
	go func() { _, err := io.Copy(io.Discard, stream); done <- err }()
	source.Close()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("live refresh survived stop")
	}
}

func TestLiveAudioResumesWithoutSeekingAndStopsAtNaturalEOF(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			t.Error("attempted to seek a non-resumable broadcast")
		}
		w.(http.Flusher).Flush()
		if calls.Add(1) == 1 {
			io.WriteString(w, "before cut")
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		io.WriteString(w, "after cut")
	}))
	defer server.Close()
	source, err := openAudioSource(t.Context(), server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	data, err := io.ReadAll(audioInput(source, true))
	if err != nil || !bytes.Equal(data, []byte("before cutafter cut")) || calls.Load() != 2 {
		t.Fatalf("data=%q calls=%d err=%v", data, calls.Load(), err)
	}
}

func TestHLSFragmentedMP4(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	audio, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-stream_loop", "12", "-i", "test-chime.wav", "-t", "3", "-c:a", "aac", "-movflags", "frag_keyframe+empty_moov+default_base_moof+skip_trailer", "-f", "mp4", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	split := bytes.Index(audio, []byte("moof")) - 4
	if split <= 0 {
		t.Fatal("missing fragmented MP4 media")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			io.WriteString(w, "#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:3,\npart.m4s\n#EXT-X-DISCONTINUITY\n#EXT-X-MAP:URI=\"init2.mp4\"\n#EXTINF:3,\npart2.m4s\n#EXT-X-ENDLIST\n")
		case "/reference":
			w.Write(audio)
		case "/init.mp4", "/init2.mp4":
			w.Write(audio[:split])
		case "/part.m4s", "/part2.m4s":
			w.Write(audio[split:])
		}
	}))
	defer server.Close()
	one, err := readStreamTestFrames(ctx, server.Client(), server.URL+"/reference", false)
	if err != nil || len(one) < 140 {
		t.Fatalf("reference frames=%d err=%v", len(one), err)
	}
	got, err := readStreamTestFrames(ctx, server.Client(), server.URL, false)
	if err != nil || !reflect.DeepEqual(got, append(one, one...)) {
		t.Fatalf("got %d packets err=%v", len(got), err)
	}
	t.Logf("%d packets across two fMP4 initialization maps", len(got))
}

func TestLiveAudioMP3CutTranscodesOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	audio, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-stream_loop", "20", "-i", "test-chime.wav", "-t", "5", "-ar", "48000", "-ac", "2", "-b:a", "128k", "-f", "mp3", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		if calls.Add(1) == 1 {
			w.Write(audio[:len(audio)/2])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		// A live server resumes at the current broadcast, losing some frames.
		w.Write(audio[len(audio)/2+1024:])
	}))
	defer server.Close()
	frames := 0
	err = streamAudioFrames(ctx, server.Client(), server.URL, false, true, func(_ context.Context, next func() ([]byte, error)) error {
		for {
			_, err := next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			frames++
		}
	})
	if err != nil || calls.Load() != 2 || frames < 230 || frames > 265 {
		t.Fatalf("got %d packets, calls=%d err=%v", frames, calls.Load(), err)
	}
	t.Logf("%d packets after live MP3 socket interruption", frames)
}

func TestLiveAudioBoundsRepeatedCutsAcrossReads(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.(http.Flusher).Flush()
		io.WriteString(w, "tiny body")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	source, err := openAudioSource(ctx, server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	_, err = io.Copy(io.Discard, audioInput(source, true))
	if err == nil || calls.Load() != 5 || ctx.Err() != nil {
		t.Fatalf("calls=%d err=%v ctx=%v", calls.Load(), err, ctx.Err())
	}
}

func TestHLSByteRangesAndInterruptedSegment(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			io.WriteString(w, "#EXTM3U\n#EXT-X-MAP:URI=\"audio\",BYTERANGE=\"4@0\"\n#EXTINF:2,\n#EXT-X-BYTERANGE:4@4\naudio\n#EXTINF:2,\n#EXT-X-BYTERANGE:4\naudio\n#EXT-X-ENDLIST\n")
			return
		}
		requests.Add(1)
		if r.Header.Get("Range") == "bytes=4-7" {
			w.Header().Set("Content-Length", "4")
			w.Header().Set("Content-Range", "bytes 4-7/16")
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, "pa")
			return
		}
		http.ServeContent(w, r, "audio", time.Time{}, strings.NewReader("initpartmoretail"))
	}))
	defer server.Close()
	source, err := openAudioSource(t.Context(), server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	data, err := io.ReadAll(audioInput(source, false))
	if err != nil || string(data) != "initpartmore" || requests.Load() != 4 {
		t.Fatalf("data=%q requests=%d err=%v", data, requests.Load(), err)
	}
}

func TestHLSDeltaUsesMediaSequenceAndCurrentMap(t *testing.T) {
	var polls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			io.WriteString(w, r.URL.Path)
			return
		}
		io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:41\n")
		if polls.Add(1) == 1 {
			io.WriteString(w, "#EXT-X-MAP:URI=\"init1\"\nfirst\n#EXT-X-MAP:URI=\"init2\"\nsecond\n")
			return
		}
		io.WriteString(w, "#EXT-X-SKIP:SKIPPED-SEGMENTS=1,RECENTLY-REMOVED-DATERANGES=\"d1\"\n#EXT-X-MAP:URI=\"init2\"\nsecond\nthird\n#EXT-X-GAP\nmissing\n#EXT-X-MAP:URI=\"init3\"\nfifth\n#EXT-X-ENDLIST\n")
	}))
	defer server.Close()
	source, err := openAudioSource(t.Context(), server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	input := audioInput(source, false)
	for i, want := range []string{"/init1/first", "/init2/second/third", "/init3/fifth"} {
		data, err := io.ReadAll(input)
		if string(data) != want || (i < 2 && err != errHLSMapChange) || (i == 2 && err != nil) {
			t.Fatalf("delta output %q err=%v", data, err)
		}
	}
	if polls.Load() != 2 {
		t.Fatal("unexpected refresh count", polls.Load())
	}
}

func TestHLSTransientSegmentFailure(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			io.WriteString(w, "#EXTM3U\nfirst\nsecond\n#EXT-X-ENDLIST\n")
			return
		}
		if r.URL.Path == "/second" && calls.Add(1) == 1 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, r.URL.Path)
	}))
	defer server.Close()
	source, err := openAudioSource(t.Context(), server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	data, err := io.ReadAll(audioInput(source, false))
	if err != nil || string(data) != "/first/second" || calls.Load() != 2 {
		t.Fatalf("body=%q calls=%d err=%v", data, calls.Load(), err)
	}
}
