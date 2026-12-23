package player

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/Cattn/maple-alexa/internal/maple"
	"github.com/Cattn/maple-alexa/internal/socketio"
	"github.com/Cattn/maple-alexa/internal/songs"
)

const (
	askTimeout   = 15 * time.Second
	speakTimeout = 20 * time.Second
	restartAfter = 3 * time.Second
	maxQueue     = 50
)

var commands = []string{"seek", "volume", "shuffle", "loop", "playIndex", "continue", "enqueue"}

type Device struct {
	ID      string
	Name    string
	API     string
	Client  *socketio.Client
	Store   *songs.Store
	Speaker Speaker

	mu       sync.Mutex
	queue    queue
	want     bool
	turn     int
	started  bool
	position time.Duration
	since    time.Time
	volume   int
	missing  map[string]bool

	control chan struct{}
	fetch   chan struct{}
	fetcher fetcher
}

func (d *Device) Run(ctx context.Context) error {
	d.queue, d.volume, d.missing = newQueue(), 50, map[string]bool{}
	d.control, d.fetch = make(chan struct{}, 1), make(chan struct{}, 1)
	d.Speaker.OnFinished(d.finished)
	d.Client.OnConnect(d.register)
	d.Client.On("connect:command", d.command(ctx))
	d.Client.On("peer:incoming", d.incoming(ctx))
	d.Client.On("peer:ended", d.ended)
	var workers sync.WaitGroup
	defer workers.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	workers.Go(func() { d.drive(ctx) })
	workers.Go(func() { d.fetchSongs(ctx) })
	return d.Client.Run(ctx)
}

func poke(channel chan struct{}) {
	select {
	case channel <- struct{}{}:
	default:
	}
}

func (d *Device) register(ctx context.Context) {
	asking, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	var reply maple.Reply
	err := d.Client.Ask(asking, "peer:register", maple.Registration{
		ID:           d.ID,
		Name:         d.Name,
		TrackCount:   d.Store.Count(),
		Capabilities: maple.Capabilities{Control: true, Receive: true, Commands: commands},
		Protocol:     1,
	}, &reply)
	if err != nil || !reply.OK {
		slog.Error("couldn't register with Maple", "device", d.Name, "error", err, "reason", reply.Error)
		return
	}
	slog.Info("connected to Maple", "device", d.Name)
	d.sendState(ctx)
	poke(d.fetch)
}

func (d *Device) now() time.Duration {
	if !d.started {
		return d.position
	}
	return d.position + time.Since(d.since)
}

func (d *Device) state() maple.State {
	d.mu.Lock()
	defer d.mu.Unlock()
	state := maple.State{
		Playing: d.started,
		Shuffle: d.queue.shuffle,
		Loop:    d.queue.loop,
		Volume:  d.volume,
		Source:  d.queue.source,
		Queue:   []maple.Track{},
	}
	if track := d.queue.current(); track != nil {
		state.Track, state.Duration = track, track.Duration
		state.Position = min(d.now().Seconds(), max(track.Duration, 0))
		upcoming := d.queue.upcoming()
		state.Queue = append(state.Queue, upcoming[:min(len(upcoming), maxQueue)]...)
	}
	return state
}

func (d *Device) sendState(ctx context.Context) {
	if err := d.Client.Emit(ctx, "connect:state", d.state()); err != nil && ctx.Err() == nil {
		slog.Debug("couldn't send the state", "device", d.Name, "error", err)
	}
}

func (d *Device) command(ctx context.Context) socketio.Handler {
	return func(args []json.RawMessage, reply socketio.Reply) {
		var request struct {
			Command maple.Command `json:"command"`
		}
		if len(args) == 0 || json.Unmarshal(args[0], &request) != nil {
			reply(maple.Reply{Error: "That command isn't valid."})
			return
		}
		reply(d.apply(request.Command))
		d.changed(ctx)
	}
}

func (d *Device) changed(ctx context.Context) {
	d.mu.Lock()
	d.keep()
	d.mu.Unlock()
	d.sendState(ctx)
	poke(d.control)
	poke(d.fetch)
}

func (d *Device) keep() {
	var ids []string
	for _, track := range d.queue.wanted() {
		ids = append(ids, track.ID)
	}
	for at := d.queue.index - 1; at >= max(0, d.queue.index-2); at-- {
		ids = append(ids[:min(len(ids), 3)], append([]string{d.queue.items[at].ID}, ids[min(len(ids), 3):]...)...)
	}
	d.Store.Keep(d, ids)
}

func (d *Device) moveTo(position time.Duration) {
	d.position, d.started = max(position, 0), false
	d.turn++
}

func (d *Device) pause() {
	d.position, d.started, d.want = d.now(), false, false
	d.turn++
}

func (d *Device) resume() {
	d.want = d.queue.current() != nil
	d.turn++
}

func (d *Device) skip(by int) {
	if d.queue.step(by) {
		d.moveTo(0)
		d.want = true
	} else if by > 0 {
		d.pause()
		d.position = 0
	} else {
		d.moveTo(0)
	}
}

func seconds(value float64) time.Duration {
	return time.Duration(value * float64(time.Second))
}

func (d *Device) apply(command maple.Command) maple.Reply {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch command.Type {
	case "toggle":
		if d.started {
			d.pause()
		} else {
			d.resume()
		}
	case "play":
		if !d.started {
			d.resume()
		}
	case "pause":
		d.pause()
	case "next":
		d.skip(1)
	case "previous":
		if d.now() > restartAfter {
			d.moveTo(0)
		} else {
			d.skip(-1)
		}
	case "seek":
		d.moveTo(seconds(command.Position))
	case "volume":
		d.volume = min(max(int(command.Volume+0.5), 0), 100)
	case "shuffle":
		d.queue.setShuffle(command.Enabled)
	case "loop":
		d.queue.setLoop(command.Mode)
	case "playIndex":
		if command.Index < 0 || command.Index >= len(d.queue.upcoming()) {
			return maple.Reply{Error: "That song is no longer in the queue."}
		}
		d.queue.index += command.Index + 1
		d.moveTo(0)
		d.want = true
	case "continue":
		if command.Snapshot == nil {
			return maple.Reply{Error: "That queue isn't valid."}
		}
		d.queue = fromSnapshot(*command.Snapshot)
		clear(d.missing)
		d.moveTo(seconds(command.Snapshot.Position))
		d.want = command.Snapshot.Playing
		return maple.Reply{OK: true, Result: &maple.QueueResult{Matched: true}}
	case "enqueue":
		if len(command.Tracks) == 0 {
			return maple.Reply{Error: "There are no songs to add."}
		}
		empty := d.queue.current() == nil
		for _, track := range command.Tracks {
			delete(d.missing, track.ID)
		}
		d.queue.add(command.Tracks, command.Next)
		if empty {
			d.moveTo(0)
			d.want = true
		}
		return maple.Reply{OK: true, Result: &maple.QueueResult{Matched: true}}
	default:
		return maple.Reply{Error: d.Name + " can't do that."}
	}
	return maple.Reply{OK: true}
}

func (d *Device) finished(id string) {
	d.mu.Lock()
	track := d.queue.current()
	if track == nil || track.ID != id || !d.started {
		d.mu.Unlock()
		return
	}
	if d.queue.loop == "one" {
		d.moveTo(0)
	} else {
		d.skip(1)
	}
	d.mu.Unlock()
	poke(d.control)
	poke(d.fetch)
}

func (d *Device) skipMissing() {
	for range d.queue.items {
		track := d.queue.current()
		if track == nil || !d.missing[track.ID] {
			return
		}
		if !d.queue.step(1) {
			break
		}
		d.moveTo(0)
	}
	if track := d.queue.current(); track != nil && d.missing[track.ID] {
		d.want = false
	}
}

func (d *Device) drive(ctx context.Context) {
	d.mu.Lock()
	volume, turn, active := d.volume, -1, false
	d.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.control:
		}
		d.mu.Lock()
		d.skipMissing()
		d.keep()
		now, want, wantVolume, position := d.turn, d.want, d.volume, d.position
		var song songs.Song
		ready := false
		if track := d.queue.current(); track != nil {
			song, ready = d.Store.Get(track.ID)
		}
		d.mu.Unlock()

		speaking, cancel := context.WithTimeout(ctx, speakTimeout)
		if wantVolume != volume {
			if err := d.Speaker.SetVolume(speaking, wantVolume); err != nil {
				slog.Warn("couldn't change the volume", "device", d.Name, "error", err)
			}
			volume = wantVolume
		}
		if now != turn && active && !(want && ready) {
			if err := d.Speaker.Pause(speaking); err != nil {
				slog.Warn("couldn't pause", "device", d.Name, "error", err)
			}
			active = false
		}
		if want && ready && now != turn {
			if err := d.Speaker.Play(speaking, song, d.Store.Path(song), position); err != nil {
				slog.Warn("couldn't play", "device", d.Name, "title", song.Title, "error", err)
			} else {
				active = true
				d.Store.Use(song.ID)
				d.mu.Lock()
				if d.turn == now {
					d.started, d.since = true, time.Now()
				}
				d.mu.Unlock()
				slog.Info("playing", "device", d.Name, "title", song.Title)
			}
			turn = now
		} else if !want {
			turn = now
		}
		cancel()
		d.sendState(ctx)
	}
}
