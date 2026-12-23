# maple-alexa

Maple Connect client for Alexa

It isn't finished yet. Your Echos show up in Connect, and you can play, pause, skip and change the volume from Maple or by voice. It hasn't been tried on a real Echo yet.

## Setting it up

You need:

- [Go](https://go.dev) 1.27 or later, and [ffmpeg](https://ffmpeg.org)
- An https address that reaches port 3100, like [Tailscale Funnel](https://tailscale.com/kb/1223/funnel)
- An app from [your apps](https://play.maple.music/developers) with `connect:device`, `transfer:receive` and `transfer:automatic`
- Echos set to English (US)

Use the Amazon account your Echos are on for both steps.

### 1. Make your skill

```sh
go run . -public https://my-pc.my-tailnet.ts.net setup
```

This walks you through letting the app make a private Alexa skill for you. Alexa then learns the name of your playlist, Maple Mix, which takes about 15 to 30 minutes. That only happens once, and new songs and playlists never need it. If it stops early, run it again and it carries on.

To call the skill something else, add `-skill "my name"` before `setup`.

### 2. Find your Echos

```sh
go run . amazon
```

This gives you a link to sign in to Amazon on its own page, so your password never goes through this app. It uses the same unofficial way in as other Alexa projects, so Amazon could change or block it.

Without this step, you name the speakers yourself with `-names`, and start them by voice.

### 3. Run it

```sh
MAPLE_CLIENT_ID=your-client-id go run . -public https://my-pc.my-tailnet.ts.net
```

The first time, it shows a link to allow the app in Maple. To use only your own account, set `MAPLE_TOKEN` to a personal token instead.

Your Echos then show up in Maple. If you share the account, use `-echos "Living Room, Kitchen"` to only include some of them.

## Talking to Alexa

Start with something queued in Maple, then talk to her like you would with any music service:

| Say "Alexa…"                        | What happens                           |
| ----------------------------------- | -------------------------------------- |
| play Maple Mix on Maple Music       | Plays the queue you last used in Maple |
| next, previous, pause, resume, stop | Controls the song                      |
| shuffle, turn off shuffle, repeat this song | Changes how the queue plays    |
| volume 5, turn it up                | Changes the volume                     |

Maple keeps up with all of these. You can't ask for a song, artist or playlist by name, because Maple keeps your library on your own devices.

### Your data

Everything is saved in the `data` folder. It includes logins that can control your Echos and your Alexa skill, so keep it private. To undo it all, delete that folder, then remove **Maple** from the devices on your Amazon account, and the skill and security profile from the developer console.

## Options

| Option    | What it does                               | Default                   |
| --------- | ------------------------------------------ | ------------------------- |
| `-public` | The https address Alexa can reach this at  |                           |
| `-echos`  | The only Echos to use, separated by commas | All of them               |
| `-names`  | Speaker names, if you skipped step 2       | `Echo`                    |
| `-skill`  | What you call the skill, used by `setup`   | `maple music`             |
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

What Alexa expects from a music skill was worked out with help from [ma-alexa-music-skill](https://github.com/312-dev/ma-alexa-music-skill).
