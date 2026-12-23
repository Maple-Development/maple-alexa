package skill

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Cattn/maple-alexa/internal/alexa"
)

const (
	Speakers = 20
)

var numbers = []string{
	"one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten",
	"eleven", "twelve", "thirteen", "fourteen", "fifteen", "sixteen", "seventeen", "eighteen", "nineteen", "twenty",
}

type object = map[string]any

func Playlist(number int) (id, phrase string) {
	return fmt.Sprintf("%s-%d", alexa.AnyPlaylist, number), "queue " + numbers[number-1]
}

func manifest(alias, public, endpoint string) object {
	name := title(alias)
	requests := func(namespace, version string, names ...string) object {
		list := []object{}
		for _, name := range names {
			list = append(list, object{"name": name})
		}
		return object{"namespace": namespace, "version": version, "requests": list}
	}
	return object{
		"manifestVersion": "1.0",
		"publishingInformation": object{
			"locales": object{"en-US": object{
				"name":           name,
				"summary":        "Plays your own music from Maple.",
				"description":    "Plays your own music from Maple on your Echo devices.",
				"examplePhrases": []string{"Alexa, play my queue on " + alias, "Alexa, play music on " + alias},
				"keywords":       []string{"music"},
				"smallIconUri":   public + "/icon-small.png",
				"largeIconUri":   public + "/icon.png",
			}},
			"isAvailableWorldwide":  false,
			"distributionCountries": []string{"US"},
			"distributionMode":      "PRIVATE",
			"category":              "STREAMING_SERVICE",
			"testingInstructions":   "A private skill for one household.",
		},
		"apis": object{"music": object{
			"endpoint": object{"uri": endpoint, "sslCertificateType": "Trusted"},
			"interfaces": []object{
				requests("Alexa.Media.Search", "1.0", "GetPlayableContent"),
				requests("Alexa.Media.Playback", "1.0", "Initiate"),
				requests("Alexa.Audio.PlayQueue", "1.0", "GetNextItem", "GetPreviousItem", "JumpToItem"),
				requests("Alexa.Media.PlayQueue", "1.0", "GetItem", "GetView", "SetShuffle", "SetLoop", "SetRepeat"),
				requests("Alexa.UserPreference", "2.0", "ReceiveFeedback"),
			},
			"locales": object{"en-US": object{
				"promptName": name,
				"aliases":    []object{{"name": alias}},
				"features":   []object{{"name": "EXPLICIT_LANGUAGE_FILTER"}},
			}},
		}},
		"privacyAndCompliance": object{
			"allowsPurchases":   false,
			"usesPersonalInfo":  false,
			"isChildDirected":   false,
			"isExportCompliant": true,
			"containsAds":       false,
			"locales": object{"en-US": object{
				"privacyPolicyUrl": "https://maple.music/privacy",
			}},
		},
	}
}

func title(text string) string {
	words := strings.Fields(text)
	for at, word := range words {
		words[at] = strings.ToUpper(word[:1]) + word[1:]
	}
	return strings.Join(words, " ")
}

func catalog(now time.Time) ([]byte, error) {
	locale := object{"country": "US", "language": "en"}
	entity := func(id string, names ...string) object {
		list := []object{}
		for _, name := range names {
			list = append(list, object{"language": "en", "value": name})
		}
		return object{
			"id":              id,
			"names":           list,
			"popularity":      object{"default": 100, "overrides": []object{{"locale": locale, "value": 100}}},
			"lastUpdatedTime": now.UTC().Format("2006-01-02T15:04:05.000Z"),
			"locales":         []object{locale},
		}
	}
	entities := []object{entity(alexa.AnyPlaylist, alexa.QueueNames...)}
	for number := 1; number <= Speakers; number++ {
		entities = append(entities, entity(Playlist(number)))
	}
	return json.Marshal(object{
		"type":     playlistType,
		"version":  json.RawMessage("2.0"),
		"locales":  []object{locale},
		"entities": entities,
	})
}
