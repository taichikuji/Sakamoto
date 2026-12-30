//go:build voicesmoke

package main

import (
	"context"
	"net/http"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

func playAudioURL(ctx context.Context, client *http.Client, streamURL string, connection func() (voice.Conn, error), channel snowflake.ID, started func()) error {
	return playResolvedAudioURL(ctx, client, streamURL, false, connection, channel, started)
}

func playResolvedAudioURL(ctx context.Context, client *http.Client, streamURL string, copyOpus bool, connection func() (voice.Conn, error), channel snowflake.ID, started func()) error {
	return streamAudioFrames(ctx, client, streamURL, copyOpus, false, func(play context.Context, next func() ([]byte, error)) error {
		conn, err := connection()
		if err != nil {
			return err
		}
		return playVoiceFrames(play, conn, channel, next, started)
	})
}
