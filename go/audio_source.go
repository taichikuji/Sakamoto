//go:build voicesmoke

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Resume a broken HTTP body at the byte already delivered to FFmpeg. A server
// that ignores Range must fail instead of replaying the beginning of a track.
// Normal EOF never reconnects; the playback owner still controls cancellation.
type audioSource struct {
	ctx        context.Context
	cancel     context.CancelFunc
	client     *http.Client
	url        string
	response   *http.Response
	offset     int64
	length     int64
	ranged     bool
	validator  string
	pending    error
	live       bool
	burstStart time.Time
	retries    int
	mu         sync.Mutex
	closed     bool
}

func directAudioURL(query string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(query))
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("provide a direct HTTP(S) audio URL")
	}
	return u, nil
}

func openAudioSource(ctx context.Context, client *http.Client, target string) (*audioSource, error) {
	return openAudioRange(ctx, client, target, 0, 0)
}

// end is exclusive. A zero end requests the entire track.
func openAudioRange(ctx context.Context, client *http.Client, target string, start, end int64) (*audioSource, error) {
	if _, err := directAudioURL(target); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	s := &audioSource{ctx: ctx, cancel: cancel, client: client, url: target, offset: start, length: end, ranged: end > 0}
	res, err := s.open()
	if err != nil {
		cancel()
		return nil, err
	}
	if s.ranged {
		if !s.canResume(res) {
			res.Body.Close()
			cancel()
			return nil, errors.New("invalid HLS byte range response")
		}
	} else if res.StatusCode != http.StatusOK {
		res.Body.Close()
		cancel()
		return nil, fmt.Errorf("audio stream returned HTTP %d", res.StatusCode)
	} else {
		s.length = res.ContentLength
	}
	validator := res.Header.Get("ETag")
	if validator == "" || strings.HasPrefix(validator, "W/") {
		validator = res.Header.Get("Last-Modified")
	}
	s.response, s.validator = res, validator
	return s, nil
}

// Retry a short outage before any bytes have reached FFmpeg. After the
// first byte, Read alone owns recovery and validates the resume position.
func (s *audioSource) open() (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		res, err := s.request(false)
		if attempt == 2 || s.ctx.Err() != nil {
			return res, err
		}
		if err != nil {
			var op *net.OpError
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.As(err, &op) {
				return nil, err
			}
		} else {
			switch res.StatusCode {
			case http.StatusRequestTimeout, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				res.Body.Close()
			default:
				return res, nil
			}
		}
		select {
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		case <-time.After(250 * time.Millisecond << attempt):
		}
	}
}

func (s *audioSource) request(resume bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Sakamoto (+https://github.com/taichikuji/Sakamoto)")
	if s.ranged {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", s.offset, s.length-1))
	} else if resume && !s.live {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", s.offset))
	}
	if resume && !s.live && s.validator != "" {
		req.Header.Set("If-Range", s.validator)
	}
	res, err := s.client.Do(req)
	// Signed stream URLs must not reach the playback error log.
	if failure, ok := err.(*url.Error); ok {
		return nil, &url.Error{Op: failure.Op, Err: failure.Err}
	}
	return res, err
}

func (s *audioSource) Read(buf []byte) (int, error) {
	for attempt := 0; ; attempt++ {
		if s.ctx.Err() != nil {
			return 0, s.ctx.Err()
		}
		err := s.pending
		s.pending = nil
		if err == nil {
			var n int
			s.mu.Lock()
			res := s.response
			s.mu.Unlock()
			n, err = res.Body.Read(buf)
			s.offset += int64(n)
			if n > 0 {
				s.pending = err
				return n, nil
			}
		}
		var network net.Error
		if err == nil || errors.Is(err, io.EOF) || attempt >= 4 || !(errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &network)) {
			return 0, err
		}
		if s.length >= 0 && s.offset == s.length {
			return 0, io.EOF
		}
		s.mu.Lock()
		old := s.response
		s.mu.Unlock()
		old.Body.Close()
		// A radio endpoint can send a few bytes before dropping repeatedly.
		// Bound the burst across Read calls as well as within a single call.
		retry := attempt
		if s.live {
			if time.Since(s.burstStart) > 30*time.Second {
				s.burstStart, s.retries = time.Now(), 0
			}
			retry = s.retries
			if retry >= 4 {
				return 0, err
			}
			s.retries++
		}
		if retry > 0 {
			timer := time.NewTimer(time.Duration(1<<uint(retry-1)) * 250 * time.Millisecond)
			select {
			case <-timer.C:
			case <-s.ctx.Done():
				timer.Stop()
				return 0, s.ctx.Err()
			}
		}
		res, reqErr := s.request(true)
		if reqErr != nil {
			// EOF before response headers is a failed reconnect, never the
			// successful end of the audio body we were resuming.
			if errors.Is(reqErr, io.EOF) {
				reqErr = io.ErrUnexpectedEOF
			}
			s.pending = reqErr
			continue
		}
		if !s.canResume(res) {
			res.Body.Close()
			return 0, errors.New("audio source could not resume at the requested byte")
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			res.Body.Close()
			return 0, s.ctx.Err()
		}
		s.response = res
		s.mu.Unlock()
	}
}

func (s *audioSource) canResume(res *http.Response) bool {
	if s.live {
		return res.StatusCode == http.StatusOK && res.ContentLength < 0
	}
	var start, end int64
	var total string
	count, err := fmt.Sscanf(res.Header.Get("Content-Range"), "bytes %d-%d/%s", &start, &end, &total)
	if res.StatusCode != http.StatusPartialContent || err != nil || count != 3 || start != s.offset || end < start {
		return false
	}
	if s.validator != "" {
		name := "Last-Modified"
		if strings.HasPrefix(s.validator, `"`) {
			name = "ETag"
		}
		if value := res.Header.Get(name); value != "" && value != s.validator {
			return false
		}
	}
	if s.ranged {
		return end == s.length-1 && res.ContentLength == s.length-s.offset
	}
	return s.length < 0 || (total == fmt.Sprint(s.length) && end == s.length-1)
}

func (s *audioSource) Close() error {
	s.mu.Lock()
	s.closed = true
	s.cancel()
	res := s.response
	s.mu.Unlock()
	return res.Body.Close()
}
