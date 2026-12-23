package alexa

import (
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/player"
)

const (
	contentPrefix = "maple."
	searchFor     = "Alexa.Media.Search.GetPlayableContent"
	startPlaying  = "Alexa.Media.Playback.Initiate"
	playNext      = "Alexa.Audio.PlayQueue.GetNextItem"
)

type object = map[string]any

const AnyPlaylist = "playlist.maple"

var QueueNames = []string{"maple mix", "my maple mix"}

type Player interface {
	Waiting() (time.Time, bool)
	Begin() (player.Item, bool)
	Following(key string) (player.Item, bool)
	Preceding(key string) (player.Item, bool)
	Jump(key string) (player.Item, bool)
	Item(key string) (player.Item, bool)
	View() []player.Item
	Modes() (shuffle bool, loop string)
	SetShuffle(on bool)
	SetLoop(mode string)
	Fetched(key string)
}

type reference struct {
	ID        string     `json:"id"`
	ContentID string     `json:"contentId"`
	Value     *reference `json:"value"`
}

type directive struct {
	Header struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
	} `json:"header"`
	Payload struct {
		ContentID         string `json:"contentId"`
		SelectionCriteria struct {
			Attributes []struct {
				Type     string `json:"type"`
				EntityID string `json:"entityId"`
				Value    string `json:"value"`
			} `json:"attributes"`
		} `json:"selectionCriteria"`
		Current      reference `json:"currentItemReference"`
		Target       reference `json:"targetItemReference"`
		TargetItemID string    `json:"targetItemId"`
		Enable       bool      `json:"enable"`
		Mode         struct {
			Status string `json:"status"`
		} `json:"mode"`
	} `json:"payload"`
}

func (r reference) unwrap() reference {
	if r.Value != nil {
		return *r.Value
	}
	return r
}

func message(namespace, name, version string, payload object) object {
	return object{
		"header":  object{"messageId": rand.Text(), "namespace": namespace, "name": name, "payloadVersion": version},
		"payload": payload,
	}
}

func refuse(kind, text string) object {
	namespace, version := "Alexa.Media", "1.0"
	if kind == "INVALID_DIRECTIVE" {
		namespace, version = "Alexa", "3.0"
	}
	return message(namespace, "ErrorResponse", version, object{"type": kind, "message": text})
}

func label(text string) object {
	return object{"speech": object{"type": "PLAIN_TEXT", "text": text}, "display": text}
}

func (s *Server) handle(body []byte) object {
	var given directive
	if err := json.Unmarshal(body, &given); err != nil {
		return refuse("INVALID_DIRECTIVE", "That request isn't valid.")
	}
	name := given.Header.Namespace + "." + given.Header.Name
	slog.Info("Alexa asked", "for", name)
	s.note(name)
	payload := given.Payload
	if name == searchFor {
		return s.search(given)
	}
	current := payload.Current.unwrap()
	content := current.ContentID
	switch name {
	case startPlaying:
		content = payload.ContentID
	case "Alexa.Media.PlayQueue.GetItem":
		current = payload.Target.unwrap()
		content = current.ContentID
	case "Alexa.UserPreference.ReceiveFeedback":
		return message("Alexa", "Response", "2.0", object{})
	}
	device := strings.TrimPrefix(content, contentPrefix)
	speaker := s.player(device)
	if speaker == nil {
		return refuse("CONTENT_NOT_FOUND", "That speaker isn't here any more.")
	}
	one := func(namespace, reply string, item player.Item, ok bool) object {
		if !ok {
			return refuse("ITEM_NOT_FOUND", "That song isn't in the queue.")
		}
		return message(namespace, reply, "1.0", object{"item": s.item(device, item)})
	}
	const queue = "Alexa.Audio.PlayQueue"
	switch name {
	case startPlaying:
		item, ok := speaker.Begin()
		if !ok {
			return refuse("CONTENT_NOT_FOUND", "Nothing is queued in Maple.")
		}
		return message("Alexa.Media.Playback", "Initiate.Response", "1.0", object{"playbackMethod": object{
			"type":      "ALEXA_AUDIO_PLAYER_QUEUE",
			"id":        rand.Text(),
			"controls":  controls(speaker),
			"rules":     object{"feedback": object{"type": "PREFERENCE", "enabled": false}},
			"firstItem": s.item(device, item),
		}})
	case playNext:
		item, ok := speaker.Following(current.ID)
		if !ok {
			return message(queue, "GetNextItem.Response", "1.0", object{"isQueueFinished": true, "item": nil})
		}
		return message(queue, "GetNextItem.Response", "1.0", object{"isQueueFinished": false, "item": s.item(device, item)})
	case queue + ".GetPreviousItem":
		item, ok := speaker.Preceding(current.ID)
		return one(queue, "GetPreviousItem.Response", item, ok)
	case queue + ".JumpToItem":
		item, ok := speaker.Jump(payload.TargetItemID)
		return one(queue, "JumpToItem.Response", item, ok)
	case "Alexa.Media.PlayQueue.GetItem":
		item, ok := speaker.Item(current.ID)
		return one(queue, "GetItem.Response", item, ok)
	case "Alexa.Media.PlayQueue.GetView":
		items := []object{}
		for _, item := range speaker.View() {
			items = append(items, s.item(device, item))
		}
		return message(queue, "GetView.Response", "1.0", object{"queueControls": controls(speaker), "items": items})
	case "Alexa.Media.PlayQueue.SetShuffle":
		speaker.SetShuffle(payload.Enable)
	case "Alexa.Media.PlayQueue.SetLoop":
		speaker.SetLoop(map[bool]string{true: "all", false: "off"}[payload.Enable])
	case "Alexa.Media.PlayQueue.SetRepeat":
		speaker.SetLoop(map[bool]string{true: "one", false: "off"}[payload.Mode.Status == "ONE"])
	default:
		slog.Warn("Alexa asked for something unknown", "name", name)
		return refuse("INVALID_DIRECTIVE", "That isn't supported.")
	}
	return message("Alexa", "Response", "3.0", object{})
}

func (s *Server) search(given directive) object {
	other := ""
	for _, attribute := range given.Payload.SelectionCriteria.Attributes {
		if attribute.Type == "MEDIA_TYPE" || attribute.Type == "LIBRARY" || attribute.EntityID == "" && attribute.Value == "" {
			continue
		}
		if attribute.EntityID != AnyPlaylist && !slices.Contains(QueueNames, strings.ToLower(attribute.Value)) {
			other = strings.TrimSpace(attribute.Type + " " + attribute.EntityID + " " + attribute.Value)
		}
	}
	if other != "" {
		slog.Info("Alexa asked for something Maple can't look up", "wanted", other)
		return refuse("CONTENT_NOT_FOUND", "Only the Maple queue can be asked for by name.")
	}
	device := s.expecting()
	if device == "" {
		device = s.latest()
	}
	if device == "" {
		return refuse("CONTENT_NOT_FOUND", "Nothing is queued in Maple.")
	}
	return message("Alexa.Media.Search", "GetPlayableContent.Response", "1.0", object{"content": object{
		"id":       contentPrefix + device,
		"metadata": object{"type": "PLAYLIST", "name": label("your Maple Mix"), "art": s.art()},
	}})
}

func (s *Server) Expect(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expected = append(s.expected, expectation{id, time.Now()})
}

func (s *Server) expecting() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.expected) > 0 {
		next := s.expected[0]
		s.expected = s.expected[1:]
		if time.Since(next.at) < expectFor && s.players[next.id] != nil {
			return next.id
		}
	}
	return ""
}

func (s *Server) latest() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	latest, when := "", time.Time{}
	for id, speaker := range s.players {
		if at, ok := speaker.Waiting(); ok && (latest == "" || at.After(when)) {
			latest, when = id, at
		}
	}
	return latest
}

func controls(speaker Player) []object {
	shuffle, loop := speaker.Modes()
	repeat := "OFF"
	if loop == "one" {
		repeat = "ONE"
	}
	return []object{
		{"type": "TOGGLE", "name": "SHUFFLE", "enabled": true, "selected": shuffle},
		{"type": "TOGGLE", "name": "LOOP", "enabled": true, "selected": loop == "all"},
		{"type": "CYCLE", "name": "REPEAT", "enabled": true, "value": object{"status": repeat}},
	}
}

func (s *Server) art() object {
	return object{"sources": []object{
		{"url": s.public + "/icon.png", "size": "X_LARGE", "widthPixels": 512, "heightPixels": 512},
	}}
}

func (s *Server) item(device string, item player.Item) object {
	address, until := s.audioAddress(device, item)
	metadata := object{
		"type": "TRACK",
		"name": label(item.Track.Title),
		"art": object{"sources": []object{
			{"url": s.coverAddress(item.Track.ID), "size": "X_LARGE", "widthPixels": 480, "heightPixels": 480},
		}},
		"authors": []object{{"name": label(item.Track.Artist)}},
	}
	if item.Track.Album != "" {
		metadata["album"] = object{"name": label(item.Track.Album)}
	}
	built := object{
		"id":           item.Key,
		"playbackInfo": object{"type": "DEFAULT"},
		"metadata":     metadata,
		"controls": []object{
			{"type": "COMMAND", "name": "NEXT", "enabled": item.Next},
			{"type": "COMMAND", "name": "PREVIOUS", "enabled": item.Previous},
			{"type": "ADJUST", "name": "SEEK_POSITION", "enabled": item.Track.Duration > 0},
		},
		"rules": object{"feedbackEnabled": false},
		"stream": object{
			"id":                   item.Key,
			"uri":                  address,
			"offsetInMilliseconds": item.Offset.Milliseconds(),
			"validUntil":           until.UTC().Format("2006-01-02T15:04:05Z"),
		},
	}
	if item.Track.Duration > 0 {
		built["durationInMilliseconds"] = int64(item.Track.Duration * 1000)
	}
	return built
}
