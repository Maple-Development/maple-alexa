package player

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/maple"
	"github.com/Maple-Development/maple-alexa/internal/peerjs"
	"github.com/Maple-Development/maple-alexa/internal/socketio"
	"github.com/Maple-Development/maple-alexa/internal/songs"
)

const (
	batchSize       = 5
	maxTries        = 3
	requestTimeout  = 90 * time.Second
	transferTimeout = 15 * time.Minute
	quietAfter      = 15 * time.Second
	busyWait        = 3 * time.Second
	offlineWait     = 15 * time.Second
	errorWait       = 10 * time.Second
)

type fetcher struct {
	mu       sync.Mutex
	active   map[string]context.CancelFunc
	rank     int
	full     bool
	activity chan struct{}
}

func (f *fetcher) busy() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.active) > 0
}

func (d *Device) needed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var ids []string
	for _, track := range d.queue.wanted() {
		if _, ok := d.Store.Get(track.ID); !ok && !d.missing[track.ID] {
			ids = append(ids, track.ID)
		}
	}
	return ids
}

func (d *Device) isCurrent(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	track := d.queue.current()
	return track != nil && track.ID == id
}

func (d *Device) giveUp(ids []string) {
	d.mu.Lock()
	for _, id := range ids {
		d.missing[id] = true
	}
	d.mu.Unlock()
	poke(d.control)
}

func (d *Device) fetchSongs(ctx context.Context) {
	f := &d.fetcher
	tries := map[string]int{}
	var again <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.fetch:
		case <-again:
		}
		again = nil
		for ctx.Err() == nil {
			needed := d.needed()
			if len(needed) == 0 {
				break
			}
			batch := needed[:min(len(needed), batchSize)]
			f.mu.Lock()
			f.full, f.rank = false, d.Store.Rank(batch[len(batch)-1])
			f.mu.Unlock()

			wait, declined := d.request(ctx, batch)
			if declined {
				d.giveUp(needed)
				break
			}
			if wait > 0 {
				again = time.After(wait)
				break
			}
			d.await(ctx, batch)
			f.mu.Lock()
			full := f.full
			f.rank = songs.Unwanted
			f.mu.Unlock()

			var lost []string
			got := false
			for _, id := range batch {
				if _, ok := d.Store.Get(id); ok {
					got = true
					delete(tries, id)
				} else if tries[id]++; tries[id] >= maxTries && !full {
					lost = append(lost, id)
					delete(tries, id)
				}
			}
			if len(lost) > 0 {
				slog.Warn("couldn't get some songs", "device", d.Name, "count", len(lost))
				d.giveUp(lost)
			}
			if full {
				if d.isCurrent(batch[0]) && !got {
					d.giveUp(batch[:1])
				}
				break
			}
			if !got && len(lost) == 0 {
				again = time.After(busyWait)
				break
			}
		}
	}
}

func (d *Device) request(ctx context.Context, ids []string) (time.Duration, bool) {
	asking, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var reply maple.Reply
	err := d.Client.Ask(asking, "peer:request", map[string]any{"trackIds": ids}, &reply)
	switch {
	case err == nil && reply.OK:
		return 0, false
	case errors.Is(err, socketio.ErrDisconnected):
		return offlineWait, false
	case err != nil:
		slog.Warn("couldn't ask for songs", "device", d.Name, "error", err)
		return errorWait, false
	}
	slog.Info("Maple didn't send songs", "device", d.Name, "reason", reply.Error)
	switch {
	case strings.Contains(reply.Error, "declined"):
		return 0, true
	case strings.HasPrefix(reply.Error, "Wait until"), strings.Contains(reply.Error, "already"):
		return busyWait, false
	case strings.HasPrefix(reply.Error, "No device"):
		return offlineWait, false
	}
	return errorWait, false
}

func (d *Device) await(ctx context.Context, batch []string) {
	f := &d.fetcher
	asked := map[string]bool{}
	for _, id := range batch {
		asked[id] = true
	}
	for {
		left := false
		for _, id := range batch {
			if _, ok := d.Store.Get(id); !ok {
				left = true
			}
		}
		f.mu.Lock()
		full := f.full
		f.mu.Unlock()
		if !left || full {
			return
		}
		if needed := d.needed(); len(needed) == 0 || d.isCurrent(needed[0]) && !asked[needed[0]] {
			d.cancelTransfers(ctx)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-f.activity:
		case <-d.fetch:
		case <-time.After(quietAfter):
			if !f.busy() {
				return
			}
		}
	}
}

func (d *Device) cancelTransfers(ctx context.Context) {
	f := &d.fetcher
	f.mu.Lock()
	var ids []string
	for id := range f.active {
		ids = append(ids, id)
	}
	f.mu.Unlock()
	for _, id := range ids {
		d.tell(ctx, "peer:cancel", map[string]any{"transferId": id})
	}
}

func (d *Device) tell(ctx context.Context, event string, value any) bool {
	asking, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	var reply maple.Reply
	if err := d.Client.Ask(asking, event, value, &reply); err != nil {
		return false
	}
	return reply.OK
}

func (d *Device) incoming(ctx context.Context) socketio.Handler {
	d.fetcher.active, d.fetcher.rank = map[string]context.CancelFunc{}, songs.Unwanted
	d.fetcher.activity = make(chan struct{}, 1)
	return func(args []json.RawMessage, _ socketio.Reply) {
		var offer maple.Offer
		if len(args) == 0 || json.Unmarshal(args[0], &offer) != nil || offer.ID == "" {
			return
		}
		receiving, cancel := context.WithTimeout(ctx, transferTimeout)
		d.fetcher.mu.Lock()
		d.fetcher.active[offer.ID] = cancel
		d.fetcher.mu.Unlock()
		go func() {
			defer func() {
				cancel()
				d.fetcher.mu.Lock()
				delete(d.fetcher.active, offer.ID)
				d.fetcher.mu.Unlock()
				poke(d.fetcher.activity)
				poke(d.control)
			}()
			if err := d.receive(receiving, offer); errors.Is(err, songs.ErrNoRoom) {
				slog.Info("the song limit is reached", "device", d.Name)
			} else if err != nil {
				slog.Warn("a song didn't arrive", "device", d.Name, "file", offer.File.Name, "error", err)
			}
		}()
	}
}

func (d *Device) receive(ctx context.Context, offer maple.Offer) error {
	d.fetcher.mu.Lock()
	rank := d.fetcher.rank
	d.fetcher.mu.Unlock()
	slot, err := d.Store.Reserve(offer.File.Size, rank)
	if err != nil {
		if errors.Is(err, songs.ErrNoRoom) {
			d.fetcher.mu.Lock()
			d.fetcher.full = true
			d.fetcher.mu.Unlock()
		}
		d.tell(ctx, "peer:respond", map[string]any{"transferId": offer.ID, "accepted": false})
		return err
	}
	if !d.tell(ctx, "peer:respond", map[string]any{"transferId": offer.ID, "accepted": true}) {
		slot.Discard()
		return errors.New("the offer ended")
	}
	song, err := peerjs.Receive(ctx, d.API, offer.ID, offer.File.Size, slot)
	if err != nil {
		slot.Discard()
	} else {
		err = slot.Save(maple.Track{
			ID:       song.ID,
			Title:    song.Title,
			Artist:   song.Artist,
			Album:    song.Album,
			Duration: song.Duration,
		}, song.Ext)
	}
	outcome := "completed"
	if err != nil {
		outcome = "failed"
	}
	telling := context.WithoutCancel(ctx)
	d.tell(telling, "peer:finish", map[string]any{"transferId": offer.ID, "outcome": outcome})
	if err == nil {
		slog.Info("saved a song", "device", d.Name, "title", song.Title)
		if d.Artwork != nil {
			d.Artwork.Arrived()
		}
	}
	return err
}

func (d *Device) ended(args []json.RawMessage, _ socketio.Reply) {
	var ended maple.Ended
	if len(args) == 0 || json.Unmarshal(args[0], &ended) != nil || ended.Reason == "completed" {
		return
	}
	d.fetcher.mu.Lock()
	cancel := d.fetcher.active[ended.TransferID]
	d.fetcher.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}
