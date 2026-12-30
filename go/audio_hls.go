//go:build voicesmoke

package main

import (
	"bufio"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Detect playlists by content because redirected station URLs and yt-dlp
// results may have neither a useful extension nor a correct Content-Type.
func audioInput(source *audioSource, live bool) io.Reader {
	reader := bufio.NewReader(source)
	if prefix, _ := reader.Peek(7); string(prefix) != "#EXTM3U" {
		source.live = live && source.length < 0
		return reader
	}
	return &hlsInput{root: source, first: reader}
}

// Fetch one segment at a time through the same checked HTTP client as ordinary
// tracks. FFmpeg never resolves a playlist URL, including relative references.
// The root request owns cancellation of segment reads and live refresh waits.
type hlsInput struct {
	root      *audioSource
	first     io.Reader
	base      *url.URL
	playlist  string
	refreshAt time.Time
	next      int64
	init      hlsSegment
	pending   []hlsSegment
	current   *audioSource
}

func (h *hlsInput) Read(buf []byte) (int, error) {
	for {
		if err := h.root.ctx.Err(); err != nil {
			return 0, err
		}
		if h.current != nil {
			n, err := h.current.Read(buf)
			if err == nil {
				return n, nil
			}
			h.current.Close()
			h.current = nil
			if err != io.EOF {
				return n, err
			}
		}
		if len(h.pending) == 0 {
			if err := h.reload(); err != nil {
				return 0, err
			}
			continue
		}
		segment := h.pending[0]
		target, err := h.base.Parse(segment.uri)
		if err != nil {
			return 0, errors.New("invalid HLS segment URI")
		}
		h.pending = h.pending[1:]
		h.current, err = openAudioRange(h.root.ctx, h.root.client, target.String(), segment.start, segment.end)
		if err != nil {
			return 0, err
		}
	}
}

func (h *hlsInput) reload() error {
	if h.first != nil {
		first := h.first
		h.first = nil
		return h.parse(first, h.root.response.Request.URL)
	}
	if h.refreshAt.IsZero() {
		return io.EOF
	}
	if delay := time.Until(h.refreshAt); delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-h.root.ctx.Done():
			timer.Stop()
			return h.root.ctx.Err()
		}
	}
	src, err := openAudioSource(h.root.ctx, h.root.client, h.playlist)
	if err != nil {
		return err
	}
	defer src.Close()
	return h.parse(src, src.response.Request.URL)
}

type hlsSegment struct {
	uri        string
	start, end int64
}

func parseHLSSegment(uri, interval string, prev hlsSegment) (hlsSegment, error) {
	if interval == "" {
		return hlsSegment{uri: uri}, nil
	}
	length, offset, explicit := strings.Cut(interval, "@")
	size, err := strconv.ParseInt(length, 10, 62)
	if err != nil || size <= 0 {
		return hlsSegment{}, errors.New("invalid HLS byte range length")
	}
	start := prev.end
	if explicit {
		start, err = strconv.ParseInt(offset, 10, 62)
		if err != nil || start < 0 {
			return hlsSegment{}, errors.New("invalid HLS byte range offset")
		}
	} else if prev.uri != uri || prev.end == 0 {
		return hlsSegment{}, errors.New("missing HLS byte range offset")
	}
	return hlsSegment{uri: uri, start: start, end: start + size}, nil
}

var hlsMapRange = regexp.MustCompile(`(?:^|,)BYTERANGE="([^"]+)"`)
var hlsURI = regexp.MustCompile(`(?:^|,)URI="([^"]+)"`)

func (h *hlsInput) parse(src io.Reader, base *url.URL) error {
	const limit = 2 << 20
	body, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil {
		return err
	}
	if len(body) > limit || !strings.HasPrefix(string(body), "#EXTM3U") {
		return errors.New("invalid or oversized HLS playlist")
	}
	var segments []hlsSegment
	var sequence int64
	var duration int
	var master, end bool
	var audio, interval string
	var init, prev hlsSegment
	for raw := range strings.SplitSeq(string(body), "\n") {
		line := strings.TrimSpace(raw)
		tag, value, _ := strings.Cut(line, ":")
		switch tag {
		case "#EXT-X-STREAM-INF":
			master = true
		case "#EXT-X-MEDIA":
			if match := hlsURI.FindStringSubmatch(value); match != nil && strings.Contains(","+value+",", ",TYPE=AUDIO,") && audio == "" {
				audio = match[1]
			}
		case "#EXT-X-MEDIA-SEQUENCE":
			sequence, err = strconv.ParseInt(value, 10, 62)
			if err != nil || sequence < 0 {
				return errors.New("invalid HLS media sequence")
			}
		case "#EXT-X-TARGETDURATION":
			duration, err = strconv.Atoi(value)
			if err != nil || duration <= 0 || duration > 86400 {
				return errors.New("invalid HLS target duration")
			}
		case "#EXT-X-MAP":
			match := hlsURI.FindStringSubmatch(value)
			if match == nil || len(segments) > 0 {
				return errors.New("unsupported HLS initialization map")
			}
			var span string
			if m := hlsMapRange.FindStringSubmatch(value); m != nil {
				span = m[1]
			}
			init, err = parseHLSSegment(match[1], span, hlsSegment{})
			if err != nil {
				return err
			}
		case "#EXT-X-ENDLIST":
			end = true
		case "#EXT-X-KEY":
			if value != "METHOD=NONE" {
				return errors.New("encrypted HLS is unsupported")
			}
		case "#EXT-X-BYTERANGE":
			interval = value
		case "#EXT-X-SKIP":
			return errors.New("unsupported HLS segment layout")
		default:
			if line != "" && line[0] != '#' {
				if len(segments) >= 32768 {
					return errors.New("too many HLS segments")
				}
				prev, err = parseHLSSegment(line, interval, prev)
				if err != nil {
					return err
				}
				interval = ""
				segments = append(segments, prev)
			}
		}
	}
	if len(segments) == 0 {
		return errors.New("empty HLS playlist")
	}
	if master {
		if h.playlist != "" {
			return errors.New("nested HLS master playlist")
		}
		if audio == "" {
			audio = segments[0].uri
		}
		variant, err := base.Parse(audio)
		if err != nil {
			return errors.New("invalid HLS variant URI")
		}
		h.playlist, h.refreshAt = variant.String(), time.Now()
		return nil
	}
	h.base, h.playlist, h.refreshAt = base, base.String(), time.Time{}
	if !end {
		if duration == 0 {
			return errors.New("missing HLS target duration")
		}
		h.refreshAt = time.Now().Add(time.Duration(duration) * time.Second / 2)
		if h.next == 0 {
			// Start close to the live edge instead of downloading old history.
			h.next = sequence + int64(len(segments)) - 3
		}
	}
	// A live window normally overlaps the previous playlist. Ignore old
	// segments even when the server renews signed URLs on every refresh.
	start := max(h.next-sequence, 0)
	if start < int64(len(segments)) {
		h.pending = segments[start:]
		h.next = sequence + int64(len(segments))
		if init.uri != "" && init != h.init {
			h.init = init
			h.pending = append([]hlsSegment{init}, h.pending...)
		}
	}
	return nil
}
