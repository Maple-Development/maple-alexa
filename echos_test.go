package main

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/Maple-Development/maple-alexa/internal/alexa"
	"github.com/Maple-Development/maple-alexa/internal/amazon"
	"github.com/Maple-Development/maple-alexa/internal/maple"
	"github.com/Maple-Development/maple-alexa/internal/songs"
)

func newHouse(t *testing.T, folder string) *house {
	t.Helper()
	store, err := songs.Open(filepath.Join(folder, "songs"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	converter := &alexa.Converter{}
	h := &house{
		api:       "http://127.0.0.1:1",
		tokens:    maple.PersonalToken("x"),
		store:     store,
		converter: converter,
		skill:     alexa.NewServer("https://pi.example", alexa.Secret{Path: "x", Key: make([]byte, 32)}, store, converter, nil),
		file:      filepath.Join(folder, "speakers.json"),
		alias:     "maple music",
		client:    &amazon.Client{HTTP: &http.Client{Transport: &amazonStub{}}},
	}
	if err := h.open(); err != nil {
		t.Fatal(err)
	}
	return h
}

func echo(name, serial string) [2]amazon.Device {
	device := amazon.Device{Name: name, Serial: serial}
	return [2]amazon.Device{device, device}
}

func TestEchosComeAndGo(t *testing.T) {
	folder := t.TempDir()
	h := newHouse(t, folder)
	ctx, cancel := context.WithCancel(t.Context())
	defer h.workers.Wait()
	defer cancel()
	kitchen := map[string][2]amazon.Device{"K": echo("Kitchen", "K")}
	h.update(ctx, kitchen)
	h.update(ctx, map[string][2]amazon.Device{"K": echo("Kitchen", "K"), "B": echo("Bedroom", "B")})
	if len(h.running) != 2 {
		t.Fatalf("running %+v", h.running)
	}
	before := h.saved["B"]
	h.update(ctx, kitchen)
	if h.running["B"] == nil {
		t.Error("dropped an Echo after one miss")
	}
	h.update(ctx, kitchen)
	if h.running["B"] != nil || h.running["K"] == nil {
		t.Error("kept the wrong Echos")
	}
	h.update(ctx, map[string][2]amazon.Device{"K": echo("Big Kitchen", "K")})
	if known := h.running["K"]; known == nil || known.echo.Device.Name != "Big Kitchen" || !h.skill.Has(h.saved["K"].ID) {
		t.Errorf("a renamed Echo became %+v", known)
	}
	again := newHouse(t, folder)
	if at, err := again.place("B"); err != nil || at != before {
		t.Errorf("came back as %+v, was %+v, %v", at, before, err)
	}
}

func TestOnlyUsesChosenEchos(t *testing.T) {
	all := func() map[string][2]amazon.Device {
		return map[string][2]amazon.Device{"L": echo("Sam’s Room", "L"), "K": echo("Kitchen", "K"), "E": echo("Everywhere", "E")}
	}
	for only, want := range map[string]int{"": 3, "sam's room": 1, "Sam’s Room, Kitchen": 2, "Sam": 0} {
		h := &house{only: split(plain(only))}
		if got := h.chosen(all()); len(got) != want {
			t.Errorf("%q chose %d, wanted %d", only, len(got), want)
		}
	}
}

func TestSharesChosenEchos(t *testing.T) {
	names := []string{"Sam’s Room", "Kitchen", "Everywhere"}
	for setting, want := range map[string][]bool{
		"":                    {true, true, true},
		"none":                {false, false, false},
		" NONE ":              {false, false, false},
		"sam's room":          {true, false, false},
		"Sam’s Room, Kitchen": {true, true, false},
		"Sam":                 {false, false, false},
	} {
		h := &house{share: split(plain(setting))}
		for i, name := range names {
			if got := h.shares(name); got != want[i] {
				t.Errorf("%q for %q: got %v, wanted %v", setting, name, got, want[i])
			}
		}
	}
}
