//go:build candidate && voicesmoke

package main

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

// Captured from 9061eb8 with discord.py 2.7.1, a dummy Steam key and
// an empty SQLite database, using Command.to_dict and the /help callback.
// Omitted defaults, empty option lists and embed flags are normalized.
// Contexts supersede dm_permission. Permission bits use decimal strings.
func TestProductionCatalogueMatchesPython(t *testing.T) {
	production = true
	defer func() { production = false }()
	raw, err := os.ReadFile("testdata/python-catalogue.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected [2]map[string]map[string]any
	if err = json.Unmarshal(raw, &expected); err != nil {
		t.Fatal(err)
	}
	cmds := []discord.SlashCommandCreate{infoCommand(), helpCommand(), anilistCommand(), clearCommand(), analyticsCommand(), steamCommand(), honeypotCommand(), lobbyCommand(), votekickCommand(), radioCommand()}
	cmds = append(cmds, loaderCommands()...)
	cmds = append(cmds, operationCommands()...)
	cmds = append(cmds, musicCommands()...)
	api := &simulatedGuildCommands{}
	if _, err = registerCommands(t.Context(), api, 1, 0, cmds); err != nil {
		t.Fatal(err)
	}
	check := func(kind int, name string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err = json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		want := expected[kind][name]
		if want == nil {
			t.Fatalf("unexpected %s", name)
		}
		delete(expected[kind], name)
		for key, val := range want {
			if !reflect.DeepEqual(got[key], val) {
				t.Errorf("%s %s: %v want %v", name, key, got[key], val)
			}
			delete(got, key)
		}
		if len(got) != 0 {
			t.Errorf("%s extra %v", name, got)
		}
	}
	for _, cmd := range api.commands {
		check(0, cmd.(discord.SlashCommandCreate).Name, cmd)
	}
	entries, err := helpCatalog(cmds)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range walkHelp(entries, "") {
		check(1, entry.Name, helpDetail(entry))
	}
	for _, remaining := range expected {
		for name := range remaining {
			t.Errorf("missing %s", name)
		}
	}
}
