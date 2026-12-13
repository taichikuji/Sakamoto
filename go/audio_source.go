//go:build voicesmoke

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Resume a broken HTTP body at the byte already delivered to FFmpeg. A server
// that ignores Range must fail instead of replaying the beginning of a track.
// Normal EOF never reconnects; the playback owner still controls cancellation.
type audioSource struct {
	ctx       context.Context
	cancel    context.CancelFunc
	client    *http.Client
	url       string
	response  *http.Response
	offset    int64
	length    int64
	validator string
	pending   error
	mu        sync.Mutex
	closed    bool
}

func openAudioSource(ctx context.Context, client *http.Client, target string) (*audioSource, error) {
	ctx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("User-Agent", "Sakamoto (+https://github.com/taichikuji/Sakamoto)")
	res, err := client.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		cancel()
		return nil, fmt.Errorf("audio stream returned HTTP %d", res.StatusCode)
	}
	validator := res.Header.Get("ETag")
	if validator == "" || strings.HasPrefix(validator, "W/") {
		validator = res.Header.Get("Last-Modified")
	}
	return &audioSource{ctx: ctx, cancel: cancel, client: client, url: target, response: res, length: res.ContentLength, validator: validator}, nil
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
		if attempt > 0 {
			timer := time.NewTimer(time.Duration(1<<uint(attempt-1)) * 250 * time.Millisecond)
			select {
			case <-timer.C:
			case <-s.ctx.Done():
				timer.Stop()
				return 0, s.ctx.Err()
			}
		}
		req, reqErr := http.NewRequestWithContext(s.ctx, http.MethodGet, s.url, nil)
		if reqErr != nil {
			return 0, reqErr
		}
		req.Header.Set("User-Agent", "Sakamoto (+https://github.com/taichikuji/Sakamoto)")
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", s.offset))
		if s.validator != "" {
			req.Header.Set("If-Range", s.validator)
		}
		res, reqErr := s.client.Do(req)
		if reqErr != nil {
			// EOF before response headers is a failed reconnect, never the
			// successful end of the audio body we were resuming.
			if errors.Is(reqErr, io.EOF) {
				reqErr = io.ErrUnexpectedEOF
			}
			s.pending = reqErr
			continue
		}
		var start, end int64
		var total string
		count, parseErr := fmt.Sscanf(res.Header.Get("Content-Range"), "bytes %d-%d/%s", &start, &end, &total)
		if res.StatusCode != http.StatusPartialContent || parseErr != nil || count != 3 || start != s.offset || end < start || (s.length >= 0 && total != fmt.Sprint(s.length)) {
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

func (s *audioSource) Close() error {
	s.mu.Lock()
	s.closed = true
	s.cancel()
	res := s.response
	s.mu.Unlock()
	return res.Body.Close()
}
