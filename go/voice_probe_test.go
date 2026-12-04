//go:build daveprobe

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/godave/golibdave"
	"github.com/disgoorg/snowflake/v2"
)

func TestOfflineDAVEVoice(t *testing.T) {
	// Two isolated connections exercise teardown and a fresh session without
	// contacting Discord or pretending to establish an encrypted media epoch.
	for _, channelID := range []snowflake.ID{3, 4} {
		gw := &probeGateway{}
		var joined, left, removed bool
		conn := voice.NewConn(1, 2, func(_ context.Context, _ snowflake.ID, channel *snowflake.ID, _, _ bool) error {
			if channel == nil {
				left = true
				return nil
			}
			joined = *channel == channelID
			return context.Canceled // No remote voice-state acknowledgement.
		}, func() { removed = true },
			voice.WithConnDaveSessionCreateFunc(golibdave.NewSession),
			voice.WithConnGatewayCreateFunc(func(godave.Session, voice.EventHandlerFunc, voice.CloseHandlerFunc, ...voice.GatewayConfigOpt) voice.Gateway {
				return gw
			}),
		)
		t.Run(channelID.String(), func(t *testing.T) {
			defer func() {
				conn.Close(context.Background())
				if !left || !removed || !gw.closed {
					t.Error("connection did not close and unregister")
				}
			}()
			if err := conn.Open(context.Background(), channelID, false, true); !errors.Is(err, context.Canceled) || !joined {
				t.Fatalf("join did not request the configured channel: %v", err)
			}
			session := conn.DAVE()
			if session.MaxSupportedProtocolVersion() < 1 {
				t.Fatal("DAVE is not advertised")
			}
			session.SetChannelID(godave.ChannelID(channelID))
			session.OnSelectProtocolAck(1)
			if !gw.keyPackage || session.Ready() {
				t.Fatal("expected an MLS key package, but no established media epoch")
			}

			// A length-prefixed 20 ms Opus silence packet, read locally only.
			reader := voice.NewOpusReader(bytes.NewReader([]byte{3, 0, 0, 0, 0xf8, 0xff, 0xfe}))
			defer reader.Close()
			frame, err := reader.ProvideOpusFrame()
			if err != nil || !bytes.Equal(frame, []byte{0xf8, 0xff, 0xfe}) {
				t.Fatalf("unexpected local Opus frame: %x, %v", frame, err)
			}
			if _, err := reader.ProvideOpusFrame(); !errors.Is(err, io.EOF) {
				t.Fatalf("fixture should be exhausted: %v", err)
			}
		})
	}
}

type probeGateway struct {
	voice.Gateway
	keyPackage bool
	closed     bool
}

func (g *probeGateway) Send(_ context.Context, op voice.Opcode, data voice.GatewayMessageData) error {
	if op == voice.OpcodeDaveMLSKeyPackage {
		if payload, ok := data.(voice.GatewayMessageDataDaveMLSKeyPackage); ok {
			g.keyPackage = len(payload) > 0
		}
	}
	return nil
}

func (g *probeGateway) Close() { g.closed = true }
