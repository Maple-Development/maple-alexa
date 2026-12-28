<p align="center">
    <img src="https://raw.githubusercontent.com/Maple-Development/maple-alexa/main/internal/alexa/icon.png" width="112" alt="Maple Icon"/>
</p>

<h3 align="center">
    <strong>Maple for Alexa</strong>
</h3>

<p align="center">
    Play your <a href="https://play.maple.music/">Maple</a> music on your Echos!
</p>

Pick an Echo in Maple's Connect list and your music moves over to it, just like any other device. You host it yourself on a Raspberry Pi or a computer that stays on, and your songs never leave your own devices, other than to play on your Echo.

- Play, pause, skip, seek and change the volume, from Maple or by voice
- Every Echo and speaker group shows up by its own name
- Works with whatever formats are in your library
- Browse and play the songs it has saved, even with Maple closed everywhere else
- Tiny! It uses around 30 MB of RAM

## Before you start

You'll need:

- **Echos set to English (US)**, and the Amazon account they're on
- **Something that stays on**, like a Raspberry Pi (even a Zero 2 W), a Linux machine or a Windows PC
- **[Tailscale](https://tailscale.com/download)** on it, signed in. It's free, and gives Alexa a safe way to reach the app. Any other https address that leads to port 3100 works too
- **A [personal token](https://play.maple.music/developers)** from Maple, with `listening:write`, `connect:device`, `transfer:receive` and `transfer:automatic` (if you already have one, turn on `listening:write` on its page and restart the app)

Setup takes about 10 minutes, plus a wait of around 15 to 30 minutes while Alexa learns a new name. You only do it once.

## Install

### Raspberry Pi & Linux

This works on 64-bit and 32-bit ARM, and on regular x86 machines. It picks the right version for you.

```sh
curl -fsSL https://github.com/Maple-Development/maple-alexa/releases/latest/download/install.sh -o install.sh
sudo sh install.sh
```

That's it! It installs everything, asks for your token, walks you through [setup](#setup), and starts by itself whenever your device does.

| To…                         | Run                              |
| --------------------------- | -------------------------------- |
| Update it                   | The same two commands again      |
| See what it's doing         | `maple-alexa logs`               |
| Start, stop or restart it   | `maple-alexa restart`            |
| Do a part of setup again    | `maple-alexa setup` or `amazon`  |
| Remove it                   | `sudo sh install.sh remove`      |

Your Linux needs to use systemd, which Raspberry Pi OS, DietPi, Debian, Ubuntu, Fedora and Arch all do.

### Windows

1. Open PowerShell, and install Tailscale and ffmpeg. Then sign in to Tailscale.

   ```powershell
   winget install Tailscale.Tailscale
   winget install Gyan.FFmpeg
   ```

2. Open a **new** PowerShell window, and download the app into its own folder:

   ```powershell
   mkdir $HOME\maple-alexa
   cd $HOME\maple-alexa
   curl.exe -fL -o maple-alexa.exe https://github.com/Maple-Development/maple-alexa/releases/latest/download/maple-alexa-windows-amd64.exe
   ```

   On an ARM PC, use `maple-alexa-windows-arm64.exe` instead.

3. Let Alexa reach it. This shows an address like `https://my-pc.my-tailnet.ts.net`:

   ```powershell
   tailscale funnel --bg 3100
   ```

4. Make a file called `maple-alexa.env` in the same folder, with that address and your token:

   ```
   PUBLIC_URL=https://my-pc.my-tailnet.ts.net
   MAPLE_TOKEN=maple_your-token
   ```

5. Go through [setup](#setup):

   ```powershell
   .\maple-alexa.exe setup
   .\maple-alexa.exe amazon
   ```

6. Start it, and leave the window open:

   ```powershell
   .\maple-alexa.exe
   ```

To start it when you sign in to Windows, press <kbd>Win</kbd> + <kbd>R</kbd>, type `shell:startup`, and put a shortcut to `maple-alexa.exe` in there. It only works while your PC is awake.

To update it, close it and do step 2 again.

### From source

You'll need [Go](https://go.dev) 1.27 or later and [ffmpeg](https://ffmpeg.org). Make a `maple-alexa.env` like in the Windows steps, then use `go run . setup`, `go run . amazon` and `go run .`.

## Setup

There are two parts, and the app walks you through both. Use **the Amazon account your Echos are on** each time.

**1. `setup` makes your own private Alexa skill.** Echos only play music that a skill gives them, so the app makes one just for you. It's never published, and only your account can use it. Amazon asks you to create a "security profile" first, which is just a login for the app.

After that, Alexa needs 15 to 30 minutes to learn the name of your playlist, **Maple Mix**. New songs and playlists never need this. If it stops early, run it again and it carries on.

**2. `amazon` finds your Echos.** You sign in on Amazon's own page, so the app never sees your password. This is what lets you pick an Echo in Maple. Without it, you can only start your music by voice.

## Using it

**From Maple:** open Connect, and pick an Echo. The first song takes a few seconds to start.

**By voice:** queue something in Maple first, then talk to Alexa like with any music service.

| Say "Alexa…"                         | What happens                           |
| ------------------------------------ | -------------------------------------- |
| "play Maple Mix on Maple Music"      | Plays the queue you last used in Maple |
| "next", "previous", "pause", "resume" | Controls the song                     |
| "shuffle", "repeat this song"        | Changes how the queue plays            |
| "volume 5", "turn it up"             | Changes the volume                     |

You can't ask for a song, artist or playlist by name yet.

## Good to know

- **Is it safe?** Alexa has to reach the app from the internet, but it only answers requests signed by Amazon and private song links.
- **It could break.** Finding and controlling Echos uses the same unofficial method as other Alexa projects, so Amazon could change it.
- **Keep the app's data private.** It has logins that can control your Echos. It's in `/var/lib/maple-alexa` if you used the installer, and in a `data` folder next to the app otherwise.
- **Sharing your Amazon account?** Everyone's Echos show up. Use the `ECHOS` setting to only include some.
- **Want it gone?** Remove the app and its data, then delete **Maple** from your Amazon devices, and the skill and security profile from the [developer console](https://developer.amazon.com/alexa/console/ask).

### Something isn't working

| Problem                                         | Try this                                                                          |
| ----------------------------------------------- | --------------------------------------------------------------------------------- |
| "Couldn't reach this app"                       | Check that `tailscale funnel status` shows port 3100. A new address can take a few minutes |
| No Echos show up in Maple                       | Do the `amazon` step again, with the account your Echos are on                    |
| Alexa finds your music, but has trouble playing | Wait a few minutes. The app notices and refreshes the skill by itself             |
| Alexa doesn't know Maple Music                  | Check that your Echo is set to English (US), and do `setup` again                 |

## Settings

These go in `maple-alexa.env` next to the app, or in `/etc/maple-alexa.env` if you used the installer. Put quotes around anything with spaces, like `ECHOS="Living Room, Kitchen"`, and restart the app after changing them.

| Setting       | What it does                                   | If you leave it out       |
| ------------- | ---------------------------------------------- | ------------------------- |
| `PUBLIC_URL`  | The https address Alexa can reach the app at   | Required                  |
| `MAPLE_TOKEN` | Your personal token                            | Required                  |
| `ECHOS`       | The only Echos to use, separated by commas     | All of them               |
| `SHARE_ECHOS` | The only Echos to share to Maple, or `none`    | All of them               |
| `DEVICE_NAME` | What this device is called in Maple              | Its own name              |
| `SKILL_NAME`  | What you call it when you talk to Alexa        | `maple music`             |
| `SONG_LIMIT`  | How many MB of songs to keep                   | `5000`                    |
| `FFMPEG`      | Where ffmpeg is                                | Finds it by itself        |
| `MAPLE_DATA`  | Where to keep songs and logins                 | `data`                    |

When it runs out of room, the songs you haven't played for longest go first.

## Development

```sh
go test ./...
```

## Credits

[ma-alexa-music-skill](https://github.com/312-dev/ma-alexa-music-skill) worked out a lot of what Alexa expects from a music skill.
