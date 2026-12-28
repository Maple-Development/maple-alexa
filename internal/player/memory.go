package player

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/maple"
)

const carryOnWithin = time.Minute

type savedEntry struct {
	maple.Track
	Key int64 `json:"key"`
}

type memory struct {
	Items    []savedEntry `json:"items"`
	Original []savedEntry `json:"original,omitempty"`
	Index    int          `json:"index"`
	Shuffle  bool         `json:"shuffle"`
	Loop     string       `json:"loop"`
	Source   maple.Source `json:"source"`
	Position float64      `json:"position"`
	Since    time.Time    `json:"since,omitzero"`
	Next     int64        `json:"next,omitempty"`
}

func remembered(list []entry) []savedEntry {
	saved := make([]savedEntry, len(list))
	for at, item := range list {
		saved[at] = savedEntry{item.Track, item.key}
	}
	return saved
}

func recalled(list []savedEntry) []entry {
	items := make([]entry, len(list))
	for at, item := range list {
		items[at] = entry{item.Track, item.Key}
	}
	return items
}

func (d *Device) remember() {
	if d.Memory == "" {
		return
	}
	d.mu.Lock()
	kept := memory{
		Items:    remembered(d.queue.items),
		Index:    d.queue.index,
		Shuffle:  d.queue.shuffle,
		Loop:     d.queue.loop,
		Source:   d.queue.source,
		Position: d.position.Seconds(),
		Next:     d.upNext,
	}
	if d.queue.original != nil {
		kept.Original = remembered(d.queue.original)
	}
	if d.started {
		kept.Since = d.since.Round(0)
	}
	d.mu.Unlock()
	data, err := json.Marshal(kept)
	if err != nil || bytes.Equal(data, d.kept) {
		return
	}
	if err := maple.WriteFile(d.Memory, data); err != nil {
		slog.Warn("couldn't save the queue", "device", d.Name, "error", err)
		return
	}
	d.kept = data
}

func (d *Device) recall() {
	if d.Memory == "" {
		return
	}
	data, err := os.ReadFile(d.Memory)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var kept memory
	if err == nil {
		err = json.Unmarshal(data, &kept)
	}
	if err != nil || kept.Index < 0 || kept.Index > len(kept.Items) {
		slog.Warn("couldn't read the saved queue", "device", d.Name, "error", err)
		return
	}
	d.kept = data
	d.queue.items, d.queue.index = recalled(kept.Items), kept.Index
	if kept.Original != nil {
		d.queue.original = recalled(kept.Original)
	}
	d.queue.shuffle, d.queue.source = kept.Shuffle, kept.Source
	d.queue.setLoop(kept.Loop)
	d.position = seconds(kept.Position)
	current := d.queue.current()
	if current == nil || kept.Since.IsZero() {
		return
	}
	away := time.Since(kept.Since)
	if left := seconds(current.Duration) - d.position - away; away < 0 || left < -carryOnWithin {
		return
	}
	d.since, d.started, d.want = kept.Since, true, true
	d.live, d.sounding, d.upNext = true, true, kept.Next
	d.recalled = true
}
