//go:build voicesmoke

package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"io"
	"regexp"
	"strings"
)

// RFC 8216 sections 4.3.2.4 and 5. Only whole segments with a
// playlist-supplied identity key are supported.
type hlsKey struct {
	uri      string
	iv       [aes.BlockSize]byte
	explicit bool
}

var keyAttribute = regexp.MustCompile(`^([A-Z0-9-]+)=("[^"]*"|[^",]+)(,|$)`)
var errHLSKey = errors.New("invalid or unsupported HLS key")

func parseHLSKey(value string) (hlsKey, error) {
	var key hlsKey
	if value == "METHOD=NONE" {
		return key, nil
	}
	var method bool
	for value != "" {
		m := keyAttribute.FindStringSubmatch(value)
		if m == nil {
			return hlsKey{}, errHLSKey
		}
		value = value[len(m[0]):]
		switch m[1] {
		case "METHOD":
			if m[2] != "AES-128" || method {
				return hlsKey{}, errHLSKey
			}
			method = true
		case "KEYFORMAT":
			if m[2] != `"identity"` {
				return hlsKey{}, errHLSKey
			}
		case "URI":
			if key.uri != "" || m[2][0] != '"' {
				return hlsKey{}, errHLSKey
			}
			key.uri = strings.Trim(m[2], `"`)
		case "IV":
			v := m[2]
			if key.explicit || len(v) < 3 || len(v) > 34 || !strings.EqualFold(v[:2], "0x") {
				return hlsKey{}, errHLSKey
			}
			if _, err := hex.Decode(key.iv[:], []byte(strings.Repeat("0", 34-len(v))+v[2:])); err != nil {
				return hlsKey{}, errHLSKey
			}
			key.explicit = true
		}
	}
	if !method || key.uri == "" {
		return hlsKey{}, errHLSKey
	}
	return key, nil
}

func (h *hlsInput) identityKey(uri string) (cipher.Block, error) {
	target, err := h.base.Parse(uri)
	if err != nil {
		return nil, errHLSKey
	}
	if target.String() == h.keyURL {
		return h.block, nil
	}
	src, err := openAudioSource(h.root.ctx, h.root.client, target.String())
	if err != nil {
		return nil, err
	}
	defer src.Close()
	key, err := io.ReadAll(io.LimitReader(src, 17))
	if err != nil || len(key) != 16 {
		return nil, errHLSKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	h.keyURL, h.block = target.String(), block
	return block, nil
}

// Bound buffering to one segment and validate padding before passing bytes
// to the decoder. Clear streams still go straight to FFmpeg.
func (h *hlsInput) readSegment(target string, segment hlsSegment) (io.ReadCloser, error) {
	key := segment.key
	if key.uri == "" {
		return openAudioRange(h.root.ctx, h.root.client, target, segment.start, segment.end)
	}
	block, err := h.identityKey(key.uri)
	if err != nil {
		return nil, err
	}
	src, err := openAudioRange(h.root.ctx, h.root.client, target, segment.start, segment.end)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	const limit = 16 << 20
	body, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil {
		return nil, err
	}
	if len(body) == 0 || len(body) > limit || len(body)%aes.BlockSize != 0 {
		return nil, errHLSKey
	}
	cipher.NewCBCDecrypter(block, key.iv[:]).CryptBlocks(body, body)
	pad := int(body[len(body)-1])
	if pad == 0 || pad > aes.BlockSize || !bytes.Equal(body[len(body)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
		return nil, errHLSKey
	}
	return io.NopCloser(bytes.NewReader(body[:len(body)-pad])), nil
}
