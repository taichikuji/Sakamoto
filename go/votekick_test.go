package main

import (
	"encoding/json"
	"os"
	"reflect"
	"sync"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

func TestVotekickVisibleContractMatchesPinnedPython(t *testing.T) {
	input, err := os.ReadFile("testdata/votekick.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Command any
		Cards   []struct {
			Outcome                      string
			Initial, Final               discord.Embed
			InitialButtons, FinalButtons []struct {
				Label    string
				Style    int
				Disabled bool
			}
		}
		Rejections []struct {
			Name, Text string
			Private    bool
		}
		Quorums []struct{ Eligible, Required int }
	}
	if err = json.Unmarshal(input, &fixture); err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(votekickCommand())
	var got any
	_ = json.Unmarshal(encoded, &got)
	if !reflect.DeepEqual(normalizeCommandPayload(got), normalizeCommandPayload(fixture.Command)) {
		t.Fatal("votekick registration differs")
	}
	for _, tt := range fixture.Quorums {
		if got := voteQuorum(tt.Eligible); got != tt.Required {
			t.Fatalf("quorum %d=%d want %d", tt.Eligible, got, tt.Required)
		}
	}
	for _, tt := range fixture.Rejections {
		state := voteStart{guild: 42, callerMember: true, callerVoice: 10, targetVoice: 10, caller: 1, target: 2}
		switch tt.Name {
		case "no guild":
			state.guild = 0
		case "not member":
			state.callerMember = false
		case "no voice":
			state.callerVoice = 0
		case "target elsewhere":
			state.targetVoice = 0
		case "self":
			state.target = 1
		case "bot":
			state.targetBot = true
		case "duplicate":
			state.duplicate = true
		}
		if text := voteStartError(state); text != tt.Text || !tt.Private {
			t.Fatalf("%s: %q want %q", tt.Name, text, tt.Text)
		}
	}
	for _, tt := range fixture.Cards {
		v := newVoiceVote(55, 42, 10, 2, 1, "Test member", 1)
		if !reflect.DeepEqual(v.embed, tt.Initial) {
			t.Fatal("initial embed differs")
		}
		if tt.Outcome != "expired" {
			v.ballot(1, true)
		}
		embed := v.finish(tt.Outcome, false)
		if !reflect.DeepEqual(embed, tt.Final) {
			got, _ := json.Marshal(embed)
			want, _ := json.Marshal(tt.Final)
			t.Fatalf("%s final: %s want %s", tt.Outcome, got, want)
		}
		for i, buttons := range []struct {
			ended    bool
			expected []struct {
				Label    string
				Style    int
				Disabled bool
			}
		}{{false, tt.InitialButtons}, {true, tt.FinalButtons}} {
			row := voteButtons(55, buttons.ended)[0].(discord.ActionRowComponent)
			for j, c := range row.Components {
				b := c.(discord.ButtonComponent)
				if b.Label != buttons.expected[j].Label || int(b.Style) != buttons.expected[j].Style || b.Disabled != buttons.expected[j].Disabled {
					t.Fatalf("button state %d differs", i)
				}
			}
		}
	}
}
func TestVotekickBallotRulesAndConcurrentDuplicate(t *testing.T) {
	v := newVoiceVote(55, 42, 10, 2, 1, "Test member", 2)
	for _, tt := range []struct {
		user, channel, target snowflake.ID
		want                  string
	}{{3, 11, 10, ":x: You must be in the original voice channel to vote."}, {2, 10, 10, ":x: The votekick target cannot vote."}, {3, 10, 0, ":x: The votekick target is no longer in the voice channel."}} {
		if got := v.voterError(tt.user, tt.channel, tt.target); got != tt.want {
			t.Fatal("voter error differs", got)
		}
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			if v.voterError(3, 10, 10) == "" {
				v.ballot(3, true)
			}
		})
	}
	wg.Wait()
	if len(v.yes) != 1 || v.embed.Fields[1].Value != "Yes: 1 · No: 0" {
		t.Fatal("parallel duplicate counted")
	}
	if got := v.voterError(3, 10, 10); got != ":x: You have already voted." {
		t.Fatal(got)
	}
	v.ballot(4, false)
	if v.ended {
		t.Fatal("negative vote ended early")
	}
	v.finish("expired", false)
	if got := v.voterError(5, 10, 10); got != "This votekick has ended." {
		t.Fatal(got)
	}
	sim := newVoiceVote(56, 42, 10, 2, 1, "Test member", 1)
	sim.ballot(1, true)
	embed := sim.finish("passed", true)
	if embed.Title != "Votekick passed (simulation)" || embed.Description != "SIMULATION: removal and rejoin-block actions for <@2> were simulated; no member was moved." {
		t.Fatal("simulation claimed a real removal")
	}
}
