package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
)

func TestInfoMatchesPinnedPython(t *testing.T) {
	input, err := os.ReadFile("testdata/info.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Command any
		Embed   discord.Embed
	}
	if err = json.Unmarshal(input, &fixture); err != nil {
		t.Fatal(err)
	}
	commandJSON, _ := json.Marshal(infoCommand())
	var command any
	_ = json.Unmarshal(commandJSON, &command)
	if !reflect.DeepEqual(normalizeCommandPayload(command), normalizeCommandPayload(fixture.Command)) {
		t.Fatalf("command differs: %s", commandJSON)
	}
	// Runtime is the one deliberate content change; system/machine are measured
	// independently below because this fixture was captured on Linux ARM64.
	fixture.Embed.Fields[2].Value = "Go " + strings.TrimPrefix(runtime.Version(), "go")
	fixture.Embed.Fields[3].Value = infoPlatform()
	got := infoEmbed(65*time.Minute, 2)
	if !reflect.DeepEqual(got, fixture.Embed) {
		t.Fatalf("got %#v want %#v", got, fixture.Embed)
	}
	if runtime.GOOS == "linux" {
		system, err := exec.Command("uname", "-s").Output()
		if err != nil {
			t.Fatal(err)
		}
		machine, err := exec.Command("uname", "-m").Output()
		if err != nil {
			t.Fatal(err)
		}
		want := strings.TrimSpace(string(system)) + " · " + strings.TrimSpace(string(machine))
		if got.Fields[3].Value != want {
			t.Fatalf("platform %q want %q", got.Fields[3].Value, want)
		}
	}
}
