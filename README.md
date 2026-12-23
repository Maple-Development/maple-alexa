# maple-alexa

Maple Connect client for Alexa

It isn't finished yet. It shows up in Connect, saves the songs you play on it, and answers Alexa when she asks for them. You have to start it by voice, because it can't control an Echo from Maple yet. It also can't set up its own Alexa skill yet.

## Running it

You need [Go](https://go.dev) 1.27 or later, [ffmpeg](https://ffmpeg.org), an https address that reaches port 3100 (like [Tailscale Funnel](https://tailscale.com/kb/1223/funnel)), and an app from [your apps](https://play.maple.music/developers) with these permissions: `connect:device`, `transfer:receive` and `transfer:automatic`.

```sh
MAPLE_CLIENT_ID=your-client-id go run . -names "Kitchen Echo, Bedroom Echo" -public https://my-pc.my-tailnet.ts.net
```

The first time, it shows a link to allow the app. To use only your own account, set `MAPLE_TOKEN` to a personal token instead.

It also shows the address to use as the skill's endpoint. Keep that private, because it's how it knows a request is for your skill.

| Option    | What it does                               | Default                   |
| --------- | ------------------------------------------ | ------------------------- |
| `-public` | The https address Alexa can reach this at  |                           |
| `-names`  | Names of the speakers, separated by commas | `Echo`                    |
| `-limit`  | How many MB of songs to keep               | `5000`                    |
| `-listen` | Address to listen on                       | `127.0.0.1:3100`          |
| `-ffmpeg` | Path to ffmpeg                             | `ffmpeg`                  |
| `-data`   | Folder for songs and the saved login       | `data`                    |
| `-api`    | Address of Maple's API                     | `https://api.maple.music` |

When the limit is reached, it removes the songs you haven't played for longest. Songs coming up soon are never removed for later ones.

## For a Raspberry Pi

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" .
```

Copy `maple-alexa` to the Pi and run it. It needs ffmpeg there too.

## Testing

```sh
go test ./...
```
