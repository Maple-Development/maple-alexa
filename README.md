# maple-alexa

Maple Connect client for Alexa

It isn't finished yet. It links to Maple, shows up in Connect, keeps a queue and saves the songs you play on it. It can't play on an Echo yet, so its speakers are silent.

## Running it

You need [Go](https://go.dev) 1.27 or later, and an app from [your apps](https://play.maple.music/developers) with these permissions: `connect:device`, `transfer:receive` and `transfer:automatic`.

```sh
MAPLE_CLIENT_ID=your-client-id go run . -names "Kitchen Echo, Bedroom Echo"
```

The first time, it shows a link to allow the app. To use only your own account, set `MAPLE_TOKEN` to a personal token instead.

| Option   | What it does                                    | Default                   |
| -------- | ----------------------------------------------- | ------------------------- |
| `-names` | Names of the speakers, separated by commas      | `Echo`                    |
| `-limit` | How many MB of songs to keep                    | `5000`                    |
| `-data`  | Folder for songs and the saved login            | `data`                    |
| `-api`   | Address of Maple's API                          | `https://api.maple.music` |

When the limit is reached, it removes the songs you haven't played for longest. Songs coming up soon are never removed for later ones.

## For a Raspberry Pi

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" .
```

Copy `maple-alexa` to the Pi and run it. Nothing else needs to be installed.

## Testing

```sh
go test ./...
```
