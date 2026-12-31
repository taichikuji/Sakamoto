//go:build voicesmoke

package main

import (
	"bufio"
	"crypto/cipher"
	"encoding/binary"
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
	hasMedia  bool
	pending   []hlsSegment
	current   io.ReadCloser
	keyURL    string
	block     cipher.Block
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
		// FFmpeg ignores a second fMP4 movie header on one pipe. Finish
		// this encoder before delivering the next initialization section.
		if h.pending[0].restart {
			h.pending[0].restart = false
			return 0, errHLSMapChange
		}
		segment := h.pending[0]
		target, err := h.base.Parse(segment.uri)
		if err != nil {
			return 0, errors.New("invalid HLS segment URI")
		}
		h.pending = h.pending[1:]
		h.current, err = h.readSegment(target.String(), segment)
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

var errHLSMapChange = errors.New("HLS initialization changed")

type hlsSegment struct {
	key        hlsKey
	restart    bool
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
var hlsSkipped = regexp.MustCompile(`(?:^|,)SKIPPED-SEGMENTS=([0-9]+)(?:,|$)`)

func (h *hlsInput) parse(src io.Reader, base *url.URL) error {
	const limit = 2 << 20
	body, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil {
		return err
	}
	if len(body) > limit || !strings.HasPrefix(string(body), "#EXTM3U") {
		return errors.New("invalid or oversized HLS playlist")
	}
	type part struct {
		media, init   hlsSegment
		gap           bool
		discontinuity bool
	}
	var segments []part
	var sequence int64
	var duration int
	var master, end, gap, delta, discontinuity bool
	var audio, interval string
	var init, prev hlsSegment
	var key hlsKey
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
			if err != nil || sequence < 0 || delta || len(segments) > 0 {
				return errors.New("invalid HLS media sequence")
			}
		case "#EXT-X-TARGETDURATION":
			duration, err = strconv.Atoi(value)
			if err != nil || duration <= 0 || duration > 86400 {
				return errors.New("invalid HLS target duration")
			}
		case "#EXT-X-MAP":
			match := hlsURI.FindStringSubmatch(value)
			if match == nil {
				return errors.New("invalid HLS initialization map")
			}
			var span string
			if m := hlsMapRange.FindStringSubmatch(value); m != nil {
				span = m[1]
			}
			init, err = parseHLSSegment(match[1], span, hlsSegment{})
			if key.uri != "" && !key.explicit {
				return errHLSKey
			}
			init.key = key
			if err != nil {
				return err
			}
		case "#EXT-X-ENDLIST":
			end = true
		case "#EXT-X-KEY":
			key, err = parseHLSKey(value)
			if err != nil {
				return err
			}
		case "#EXT-X-BYTERANGE":
			interval = value
		case "#EXT-X-GAP":
			gap = true
		case "#EXT-X-DISCONTINUITY":
			discontinuity = true
		case "#EXT-X-SKIP":
			match := hlsSkipped.FindStringSubmatch(value)
			if match == nil || delta || len(segments) != 0 {
				return errors.New("invalid HLS delta update")
			}
			skipped, err := strconv.ParseUint(match[1], 10, 32)
			if err != nil {
				return errors.New("invalid HLS skipped count")
			}
			// A delta omits a prefix but retains the original media sequence.
			sequence += int64(skipped)
			delta = true
		default:
			if line != "" && line[0] != '#' {
				if len(segments) >= 32768 {
					return errors.New("too many HLS segments")
				}
				prev, err = parseHLSSegment(line, interval, prev)
				prev.key = key
				if key.uri != "" && !key.explicit {
					binary.BigEndian.PutUint64(prev.key.iv[8:], uint64(sequence)+uint64(len(segments)))
				}
				if err != nil {
					return err
				}
				interval = ""
				segments = append(segments, part{media: prev, init: init, gap: gap, discontinuity: discontinuity})
				discontinuity = false
				gap = false
			}
		}
	}
	if len(segments) == 0 && (!delta || master) {
		return errors.New("empty HLS playlist")
	}
	if master {
		if h.playlist != "" {
			return errors.New("nested HLS master playlist")
		}
		if audio == "" {
			audio = segments[0].media.uri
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
		if h.next == 0 && len(segments) > 3 {
			// Start close to the live edge instead of downloading old history.
			h.next = sequence + int64(len(segments)) - 3
		}
	}
	// A live window normally overlaps the previous playlist. Ignore old
	// segments even when the server renews signed URLs on every refresh.
	start := max(h.next-sequence, 0)
	if start < int64(len(segments)) {
		h.pending = make([]hlsSegment, 0, int64(len(segments))-start)
		h.next = sequence + int64(len(segments))
		for _, p := range segments[start:] {
			if p.gap {
				continue
			}
			if p.init.uri != "" && (p.init != h.init || p.discontinuity) {
				h.init = p.init
				p.init.restart = h.hasMedia
				h.pending = append(h.pending, p.init)
			} else if p.discontinuity && h.hasMedia {
				p.media.restart = true
			}
			h.pending = append(h.pending, p.media)
			h.hasMedia = true
		}
	}
	return nil
}
