package player

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/Maple-Development/maple-alexa/internal/covers"
	"github.com/Maple-Development/maple-alexa/internal/maple"
	"github.com/Maple-Development/maple-alexa/internal/socketio"
)

const (
	shareTimeout       = 10 * time.Second
	coverTimeout       = 15 * time.Second
	maxShareText       = 512
	maxPlaybackSeconds = 86400
	maxCoverBytes      = 3 << 20
	fallbackTitle      = "Unknown Title"
)

var (
	shareEvery = 30 * time.Second
	pauseLease = 85 * time.Second
)

type shareSnap struct {
	seq        int
	rev        int
	active     bool
	transition bool
	playing    bool
	track      maple.Track
	position   float64
	connects   int
	ownerSeq   int
	ownerID    string
}

type shareSession struct {
	seq          int
	id           string
	track        maple.Track
	recorded     bool
	seenOwn      bool
	coverStarted bool
	ceded        bool
	stopped      bool
	playing      bool
	needResume   bool
	pausedAt     time.Time
	lastRev      int
	lastSentAt   time.Time
	lastPos      float64
	cancelArt    context.CancelFunc
}

func (s *shareSession) cancelCover() {
	if s.cancelArt != nil {
		s.cancelArt()
		s.cancelArt = nil
	}
}

func (s *shareSession) cede() {
	s.ceded = true
	s.cancelCover()
}

func newPlaybackID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

func cleanText(value string) string {
	value = strings.TrimSpace(value)
	size := 0
	for at, letter := range value {
		if size += utf16.RuneLen(letter); size > maxShareText {
			return strings.TrimSpace(value[:at])
		}
	}
	return value
}

func cleanTitle(value string) string {
	if text := cleanText(value); text != "" {
		return text
	}
	return fallbackTitle
}

func cleanDuration(value float64) *float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
		return nil
	}
	clamped := min(value, maxPlaybackSeconds)
	return &clamped
}

func cleanPosition(value float64, duration *float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0
	}
	clamped := min(value, maxPlaybackSeconds)
	if duration != nil {
		clamped = min(clamped, *duration)
	}
	return clamped
}

func (d *Device) startPlay() {
	current := d.queue.current()
	if current == nil {
		d.stopPlay()
		return
	}
	d.playSeq++
	d.playRev++
	d.playActive = true
	d.playNew = false
	d.playSeeking = false
	d.recalled = false
	d.playTrack = current.Track
	poke(d.shareCh)
}

func (d *Device) stopPlay() {
	d.playSeeking = false
	if !d.playActive {
		return
	}
	d.playActive = false
	d.playRev++
	poke(d.shareCh)
}

func (d *Device) touchPlay() {
	if !d.playActive {
		return
	}
	d.playRev++
	poke(d.shareCh)
}

func (d *Device) ownership(args []json.RawMessage, _ socketio.Reply) {
	var event maple.PlaybackOwnership
	if len(args) == 0 || json.Unmarshal(args[0], &event) != nil {
		return
	}
	d.mu.Lock()
	d.ownerSeq++
	d.ownerID = event.PlaybackID
	d.mu.Unlock()
	poke(d.shareCh)
}

func (d *Device) shareSnapshot() shareSnap {
	d.mu.Lock()
	defer d.mu.Unlock()
	return shareSnap{
		seq:        d.playSeq,
		rev:        d.playRev,
		active:     d.playActive,
		transition: d.playNew,
		playing:    d.started || d.playSeeking,
		track:      d.playTrack,
		position:   d.now().Seconds(),
		connects:   d.connects,
		ownerSeq:   d.ownerSeq,
		ownerID:    d.ownerID,
	}
}

func (d *Device) shareAsk(ctx context.Context, event string, payload any) (maple.Reply, error) {
	asking, cancel := context.WithTimeout(ctx, shareTimeout)
	defer cancel()
	var reply maple.Reply
	err := d.Client.Ask(asking, event, payload, &reply)
	return reply, err
}

func (d *Device) missingPermission(reply maple.Reply) bool {
	if reply.OK || !strings.Contains(reply.Error, "listening:write") {
		return false
	}
	if d.ShareDenied.CompareAndSwap(false, true) {
		slog.Warn("not sharing what you're listening to: turn on listening:write at https://play.maple.music/developers and restart")
	}
	return true
}

func (d *Device) startPayload(id string, track maple.Track, playing bool, pos float64, resume bool) maple.PlaybackStart {
	duration := cleanDuration(track.Duration)
	return maple.PlaybackStart{
		PlaybackID:   id,
		Title:        cleanTitle(track.Title),
		Artist:       cleanText(track.Artist),
		Album:        cleanText(track.Album),
		Duration:     duration,
		Playing:      playing,
		Position:     cleanPosition(pos, duration),
		PlaybackRate: 1,
		Resume:       resume,
	}
}

func (d *Device) updatePayload(id string, track maple.Track, playing bool, pos float64) maple.PlaybackUpdate {
	duration := cleanDuration(track.Duration)
	return maple.PlaybackUpdate{
		PlaybackID:   id,
		Playing:      playing,
		Position:     cleanPosition(pos, duration),
		PlaybackRate: 1,
		Duration:     duration,
	}
}

func (d *Device) launchCover(ctx context.Context, cur *shareSession) {
	if cur.coverStarted || d.Artwork == nil || d.API == "" {
		return
	}
	cur.coverStarted = true
	artCtx, cancel := context.WithCancel(ctx)
	cur.cancelArt = cancel
	go d.uploadCover(artCtx, cur.id, cur.track.ID)
}

func (d *Device) uploadCover(ctx context.Context, playbackID, trackID string) {
	if trackID == "" {
		return
	}
	getCtx, cancelGet := context.WithTimeout(ctx, currentWait)
	data, err := d.Artwork.Get(getCtx, trackID, covers.Large)
	cancelGet()
	if err != nil || len(data) == 0 || len(data) > maxCoverBytes || ctx.Err() != nil {
		return
	}
	kind, filename, ok := coverFormat(data)
	if !ok {
		return
	}
	for renew := range 2 {
		if ctx.Err() != nil {
			return
		}
		token, err := d.Client.Token(ctx, renew == 1)
		if err != nil || token == "" {
			return
		}
		status, err := d.putCover(ctx, token, playbackID, data, kind, filename)
		if err != nil {
			slog.Debug("couldn't upload cover", "device", d.Name, "error", err)
			return
		}
		if status == http.StatusUnauthorized && renew == 0 {
			continue
		}
		if status >= 400 {
			slog.Debug("Maple refused the cover", "device", d.Name, "status", status)
		}
		return
	}
}

func coverFormat(data []byte) (kind, filename string, ok bool) {
	switch http.DetectContentType(data) {
	case "image/jpeg":
		return "image/jpeg", "cover.jpg", true
	case "image/png":
		return "image/png", "cover.png", true
	case "image/gif":
		return "image/gif", "cover.gif", true
	default:
		return "", "", false
	}
}

func (d *Device) putCover(ctx context.Context, token, playbackID string, data []byte, kind, filename string) (int, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("playbackId", playbackID); err != nil {
		return 0, err
	}
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="albumArt"; filename=%q`, filename))
	header.Set("Content-Type", kind)
	part, err := form.CreatePart(header)
	if err != nil {
		return 0, err
	}
	if _, err := part.Write(data); err != nil {
		return 0, err
	}
	if err := form.Close(); err != nil {
		return 0, err
	}
	putCtx, cancel := context.WithTimeout(ctx, coverTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(putCtx, http.MethodPut, strings.TrimRight(d.API, "/")+"/user/manage/me/albumArt", &body)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", form.FormDataContentType())
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	return response.StatusCode, nil
}

func stopTimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

func (d *Device) sharing(ctx context.Context) {
	var cur *shareSession
	var pendingStop string
	ownIDs := map[string]bool{}
	lastConnects, lastOwnerSeq := 0, 0
	heartbeat := time.NewTimer(time.Hour)
	stopTimer(heartbeat)
	defer func() {
		stopTimer(heartbeat)
		if cur != nil {
			cur.cancelCover()
			if cur.recorded && !cur.ceded && !cur.stopped && !d.ShareDenied.Load() {
				stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
				_, _ = d.shareAsk(stopCtx, "playbackStop", maple.PlaybackStop{PlaybackID: cur.id})
				cancel()
			}
		}
	}()

	resetHeartbeat := func() {
		stopTimer(heartbeat)
		heartbeat.Reset(shareEvery)
	}

	sendStart := func(session *shareSession, snap shareSnap, resume bool) (ok bool, disconnected bool) {
		payload := d.startPayload(session.id, session.track, snap.playing, snap.position, resume)
		reply, err := d.shareAsk(ctx, "playbackStart", payload)
		if err != nil {
			if errors.Is(err, socketio.ErrDisconnected) {
				return false, true
			}
			slog.Debug("couldn't share playback", "device", d.Name, "error", err)
			return false, false
		}
		if d.missingPermission(reply) {
			return false, false
		}
		if !reply.OK {
			slog.Debug("Maple didn't accept playback", "device", d.Name, "reason", reply.Error)
			return false, false
		}
		session.recorded = true
		session.stopped = false
		session.needResume = false
		session.playing = snap.playing
		session.lastRev = snap.rev
		session.lastSentAt = time.Now()
		session.lastPos = payload.Position
		if !snap.playing {
			session.pausedAt = time.Now()
			stopTimer(heartbeat)
		} else {
			resetHeartbeat()
		}
		d.launchCover(ctx, session)
		return true, false
	}

	startFresh := func(snap shareSnap) {
		if cur != nil {
			cur.cancelCover()
		}
		stopTimer(heartbeat)
		pendingStop = ""
		id := newPlaybackID()
		ownIDs[id] = true
		cur = &shareSession{seq: snap.seq, id: id, track: snap.track, lastRev: snap.rev}
		sendStart(cur, snap, false)
	}

	sendUpdate := func(session *shareSession, snap shareSnap) (ok bool, disconnected bool) {
		payload := d.updatePayload(session.id, session.track, snap.playing, snap.position)
		reply, err := d.shareAsk(ctx, "playbackUpdate", payload)
		if err != nil {
			if errors.Is(err, socketio.ErrDisconnected) {
				return false, true
			}
			slog.Debug("couldn't update playback", "device", d.Name, "error", err)
			return false, false
		}
		if d.missingPermission(reply) {
			return false, false
		}
		if !reply.OK {
			return false, false
		}
		session.playing = snap.playing
		session.lastRev = snap.rev
		session.lastSentAt = time.Now()
		session.lastPos = payload.Position
		if snap.playing {
			resetHeartbeat()
		} else {
			session.pausedAt = time.Now()
			stopTimer(heartbeat)
		}
		return true, false
	}

	sendStop := func(id string) {
		reply, err := d.shareAsk(ctx, "playbackStop", maple.PlaybackStop{PlaybackID: id})
		if err != nil {
			if errors.Is(err, socketio.ErrDisconnected) {
				pendingStop = id
				return
			}
			slog.Debug("couldn't stop playback", "device", d.Name, "error", err)
			return
		}
		pendingStop = ""
		d.missingPermission(reply)
	}

	resumeFromPause := func(session *shareSession, snap shareSnap) {
		ok, disconnected := sendStart(session, snap, true)
		if ok || disconnected || d.ShareDenied.Load() {
			return
		}
		startFresh(snap)
	}

	for {
		tick := false
		select {
		case <-ctx.Done():
			return
		case <-d.shareCh:
		case <-heartbeat.C:
			tick = true
		}
		if d.ShareDenied.Load() {
			stopTimer(heartbeat)
			if cur != nil {
				cur.cancelCover()
			}
			return
		}

		snap := d.shareSnapshot()
		reconnected := snap.connects != lastConnects
		lastConnects = snap.connects
		ownerChanged := snap.ownerSeq != lastOwnerSeq
		lastOwnerSeq = snap.ownerSeq

		if ownerChanged && cur != nil && cur.recorded && !cur.ceded && !cur.stopped {
			if snap.ownerID == cur.id {
				cur.seenOwn = true
				clear(ownIDs)
				ownIDs[cur.id] = true
			} else if cur.seenOwn && snap.ownerID != "" && !ownIDs[snap.ownerID] {
				if cur.playing {
					cur.cede()
					stopTimer(heartbeat)
				} else {
					cur.needResume = true
				}
			} else if cur.seenOwn && snap.ownerID == "" && !cur.playing {
				cur.needResume = true
			}
		}

		if reconnected && pendingStop != "" {
			sendStop(pendingStop)
			if d.ShareDenied.Load() {
				return
			}
		}
		if reconnected && cur != nil && cur.recorded && !cur.ceded && !cur.stopped {
			cur.needResume = true
		}

		if !snap.active {
			stopTimer(heartbeat)
			if cur != nil {
				cur.cancelCover()
				if cur.recorded && !cur.ceded && !cur.stopped {
					sendStop(cur.id)
				}
				cur.stopped = true
				cur.playing = false
			}
			continue
		}

		if snap.transition {
			continue
		}

		if cur == nil || snap.seq != cur.seq {
			startFresh(snap)
			continue
		}

		if cur.ceded {
			stopTimer(heartbeat)
			continue
		}

		if !cur.recorded {
			if snap.playing && (reconnected || snap.rev != cur.lastRev) {
				resume := snap.ownerSeq > 0 && snap.ownerID == cur.id
				sendStart(cur, snap, resume)
			}
			continue
		}

		if cur.stopped {
			if snap.playing {
				ok, disconnected := sendStart(cur, snap, true)
				if !ok && !disconnected && !d.ShareDenied.Load() {
					cur.cede()
					stopTimer(heartbeat)
				}
			}
			continue
		}

		if cur.needResume {
			if !snap.playing {
				cur.lastRev = snap.rev
				stopTimer(heartbeat)
				continue
			}
			wasPlaying := cur.playing
			ok, disconnected := sendStart(cur, snap, true)
			if !ok && !disconnected && !d.ShareDenied.Load() {
				if wasPlaying {
					cur.cede()
					stopTimer(heartbeat)
				} else {
					startFresh(snap)
				}
			}
			continue
		}

		if snap.rev != cur.lastRev {
			switch {
			case !cur.playing && snap.playing:
				if !cur.pausedAt.IsZero() && time.Since(cur.pausedAt) >= pauseLease {
					resumeFromPause(cur, snap)
				} else {
					ok, disconnected := sendUpdate(cur, snap)
					if disconnected {
						cur.needResume = true
					} else if !ok && !d.ShareDenied.Load() {
						resumeFromPause(cur, snap)
					}
				}
			case cur.playing && !snap.playing:
				stopTimer(heartbeat)
				ok, disconnected := sendUpdate(cur, snap)
				if disconnected {
					cur.needResume = true
					cur.playing = false
					cur.pausedAt = time.Now()
					cur.lastRev = snap.rev
				} else if !ok && !d.ShareDenied.Load() {
					cur.cede()
				}
			default:
				if !cur.playing && !cur.pausedAt.IsZero() && time.Since(cur.pausedAt) >= pauseLease {
					cur.lastRev = snap.rev
					continue
				}
				duration := cleanDuration(cur.track.Duration)
				pos := cleanPosition(snap.position, duration)
				if cur.playing && time.Since(cur.lastSentAt) < time.Second && math.Abs(pos-(cur.lastPos+time.Since(cur.lastSentAt).Seconds())) < 1 {
					cur.lastRev = snap.rev
					continue
				}
				ok, disconnected := sendUpdate(cur, snap)
				if disconnected {
					cur.needResume = true
				} else if !ok && !d.ShareDenied.Load() {
					cur.cede()
					stopTimer(heartbeat)
				}
			}
			continue
		}

		if tick && cur.playing {
			ok, disconnected := sendUpdate(cur, snap)
			if disconnected {
				cur.needResume = true
				stopTimer(heartbeat)
			} else if !ok && !d.ShareDenied.Load() {
				cur.cede()
				stopTimer(heartbeat)
			}
		}
	}
}
