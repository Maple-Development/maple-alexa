package player

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/covers"
	"github.com/Maple-Development/maple-alexa/internal/maple"
	"github.com/Maple-Development/maple-alexa/internal/socketio"
	"github.com/Maple-Development/maple-alexa/internal/songs"
)

const (
	savedSongs   = "saved"
	artworkWait  = 8 * time.Second
	currentWait  = 30 * time.Second
	artworkStart = "data:image/jpeg;base64,"
)

type Artwork interface {
	Get(ctx context.Context, id string, size covers.Size) ([]byte, error)
	Arrived()
}

type collection struct {
	maple.Collection
	tracks []maple.Track
}

func byName(a, b maple.Track) int {
	return cmp.Or(cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)), cmp.Compare(a.ID, b.ID))
}

func albumID(name string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(name))))
	return hex.EncodeToString(sum[:8])
}

func saved(list []songs.Song) collection {
	all := collection{Collection: maple.Collection{Kind: "playlist", ID: savedSongs, Name: "Saved songs", Count: len(list)}}
	for _, song := range list {
		all.tracks = append(all.tracks, song.Track)
	}
	slices.SortFunc(all.tracks, byName)
	return all
}

func albums(list []songs.Song) []collection {
	found := map[string]*collection{}
	for _, track := range saved(list).tracks {
		if strings.TrimSpace(track.Album) == "" {
			continue
		}
		id := albumID(track.Album)
		if found[id] == nil {
			found[id] = &collection{Collection: maple.Collection{Kind: "album", ID: id, Name: track.Album, Subtitle: track.Artist}}
		}
		album := found[id]
		album.tracks = append(album.tracks, track)
		album.Count++
		if album.Subtitle != track.Artist {
			album.Subtitle = "Various artists"
		}
	}
	all := make([]collection, 0, len(found))
	for _, album := range found {
		all = append(all, *album)
	}
	slices.SortFunc(all, func(a, b collection) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ID, b.ID))
	})
	return all
}

func (d *Device) collection(kind, id string) (collection, bool) {
	list := d.Store.List()
	switch {
	case kind == "library":
		all := saved(list)
		all.Kind, all.ID, all.Name = "library", "library", "Saved songs"
		return all, true
	case kind == "playlist" && id == savedSongs:
		return saved(list), true
	case kind == "album":
		all := albums(list)
		if at := slices.IndexFunc(all, func(album collection) bool { return album.ID == id }); at >= 0 {
			return all[at], true
		}
	}
	return collection{}, false
}

func page[T any](list []T, offset, limit int) []T {
	from := min(max(offset, 0), len(list))
	return append([]T{}, list[from:min(from+max(limit, 0), len(list))]...)
}

func (d *Device) query(ctx context.Context) socketio.Handler {
	return func(args []json.RawMessage, reply socketio.Reply) {
		var request struct {
			Query maple.Query `json:"query"`
		}
		if len(args) == 0 || json.Unmarshal(args[0], &request) != nil {
			reply(maple.Reply{Error: "That request isn't valid."})
			return
		}
		go func() {
			result := d.answer(ctx, request.Query)
			if result == nil {
				reply(maple.Reply{Error: "That isn't on " + d.Name + "."})
				return
			}
			result["type"] = request.Query.Type
			reply(map[string]any{"ok": true, "result": result})
		}()
	}
}

func (d *Device) answer(ctx context.Context, query maple.Query) map[string]any {
	switch query.Type {
	case "library":
		list := d.Store.List()
		playlists := []maple.Collection{}
		if len(list) > 0 {
			playlists = append(playlists, saved(list).Collection)
		}
		return map[string]any{"playlists": playlists, "albumCount": len(albums(list)), "trackCount": len(list)}
	case "albums":
		all := albums(d.Store.List())
		items := []maple.Collection{}
		for _, album := range page(all, query.Offset, query.Limit) {
			items = append(items, album.Collection)
		}
		return map[string]any{"items": items, "offset": query.Offset, "total": len(all)}
	case "collection":
		found, ok := d.collection(query.Kind, query.ID)
		if !ok {
			return nil
		}
		return map[string]any{
			"collection": found.Collection,
			"tracks":     page(found.tracks, query.Offset, query.Limit),
			"offset":     query.Offset,
			"total":      len(found.tracks),
		}
	case "artwork":
		return map[string]any{"artwork": d.artwork(ctx, query.Items)}
	}
	return nil
}

func (d *Device) artwork(ctx context.Context, items []maple.ArtworkRef) map[string]*string {
	ctx, cancel := context.WithTimeout(ctx, artworkWait)
	defer cancel()
	found := make(map[string]*string, len(items))
	var mu sync.Mutex
	var workers sync.WaitGroup
	for _, item := range items {
		workers.Go(func() {
			track := item.ID
			if item.Kind != "track" {
				track = ""
				if group, ok := d.collection(item.Kind, item.ID); ok && len(group.tracks) > 0 {
					track = group.tracks[0].ID
				}
			}
			picture := d.picture(ctx, track, covers.Small)
			mu.Lock()
			defer mu.Unlock()
			found[item.Kind+":"+item.ID] = picture
		})
	}
	workers.Wait()
	return found
}

func (d *Device) picture(ctx context.Context, track string, size covers.Size) *string {
	if d.Artwork == nil || track == "" {
		return nil
	}
	data, err := d.Artwork.Get(ctx, track, size)
	if err != nil || len(data) == 0 {
		return nil
	}
	text := artworkStart + base64.StdEncoding.EncodeToString(data)
	return &text
}

func (d *Device) currentArtwork(ctx context.Context) {
	d.mu.Lock()
	id := ""
	if track := d.queue.current(); track != nil {
		id = track.ID
	}
	stale := id != "" && id != d.shown.id && d.Artwork != nil
	if stale {
		d.shown = shown{id: id}
	}
	d.mu.Unlock()
	if !stale {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(ctx, currentWait)
		defer cancel()
		picture := d.picture(ctx, id, covers.Medium)
		d.mu.Lock()
		defer d.mu.Unlock()
		if picture != nil && d.shown.id == id {
			d.shown.picture = *picture
			poke(d.report)
		}
	}()
}

func (d *Device) playCollection(command maple.Command) maple.Reply {
	found, ok := d.collection(command.Kind, command.ID)
	if !ok || len(found.tracks) == 0 {
		return maple.Reply{Error: "That isn't on " + d.Name + "."}
	}
	tracks := found.tracks
	shuffle := command.Kind == "library" && command.TrackID == ""
	if shuffle {
		rand.Shuffle(len(tracks), func(a, b int) { tracks[a], tracks[b] = tracks[b], tracks[a] })
	}
	at := max(0, slices.IndexFunc(tracks, func(track maple.Track) bool { return track.ID == command.TrackID }))
	d.queue = fromSnapshot(maple.Snapshot{
		Before:  tracks[:at],
		Current: tracks[at],
		Queue:   tracks[at+1:],
		Shuffle: shuffle,
		Loop:    d.queue.loop,
		Source:  maple.Source{Type: found.Kind, ID: found.ID, Label: found.Name},
	})
	clear(d.missing)
	d.moveTo(0)
	d.want = true
	d.playNew = true
	return maple.Reply{OK: true}
}
