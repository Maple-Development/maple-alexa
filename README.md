# maple-alexa

Maple Connect client for Alexa

It isn't finished yet. Your Echos show up in Connect, and you can play, pause, skip and change the volume from Maple or by voice.

## On a Raspberry Pi

Any Pi with a 64-bit or 32-bit Raspberry Pi OS or DietPi works, even a Zero 2 W. Set up [Tailscale](https://tailscale.com/download) on it first, or have another https address that reaches port 3100.

```sh
curl -fsSL https://github.com/Maple-Development/maple-alexa/releases/latest/download/install.sh -o install.sh
sudo sh install.sh
```

It asks for a [personal token](https://play.maple.music/developers) with `connect:device`, `transfer:receive` and `transfer:automatic`, then walks you through making your skill and finding your Echos. After that, it starts by itself whenever the Pi does.

- **Update:** run the same two commands again
- **See what it's doing:** `maple-alexa logs`
- **Do a step again:** `maple-alexa setup` or `maple-alexa amazon`
- **Remove it:** `sudo sh install.sh remove`

With Tailscale, it uses Funnel to put this app on the internet so Alexa can reach it. Only requests signed by Amazon and private song links are answered.

## By hand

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

Maple keeps up with all of these. You can't ask for a song, artist or playlist by name yet.

You can also open an Echo in Maple to browse and play the songs saved on the Pi, even when no other device with your music is open.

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

## Testing

```sh
go test ./...
```

What Alexa expects from a music skill was worked out with help from [ma-alexa-music-skill](https://github.com/312-dev/ma-alexa-music-skill).
