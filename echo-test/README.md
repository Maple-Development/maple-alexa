# Echo test

A small test to see how well Maple could play music on an Echo. It checks playing, pausing, skipping, audio formats and speaker groups, and times each one. It isn't part of the real app.

You need [Node.js](https://nodejs.org) 22.19 or later, [Tailscale](https://tailscale.com), and an Echo set to English (US).

## 1. Make the skill

1. Sign in to the [Alexa developer console](https://developer.amazon.com/alexa/console/ask) with the Amazon account your Echo is on.
2. Press **Create Skill**. Name it `Maple Player`, and pick **English (US)**, **Music & Audio**, **Custom**, **Provision your own** and **Start from Scratch**.
3. Under **Interaction Model → JSON Editor**, paste everything in [`skill/en-US.json`](skill/en-US.json) and save.
4. Under **Interfaces**, turn on **Audio Player** and save.
5. Under **Endpoint**, pick **AWS Lambda ARN** and copy **Your Skill ID**. Then switch to **HTTPS** and leave the page open.

## 2. Set up this computer

```sh
npm install
cp .env.example .env
```

Put your skill ID in `.env`. Then make this test reachable by Alexa, and leave it running:

```sh
tailscale funnel 3100
```

Put the `https://` address it shows in `.env` as `PUBLIC_URL`. Only the skill and test sounds can be reached from outside, not the test page.

## 3. Finish the skill

1. Back under **Endpoint**, with **HTTPS** picked, set **Default Region** to your address with `/alexa` at the end, like `https://my-pc.my-tailnet.ts.net/alexa`.
2. Below it, pick **My development endpoint has a certificate from a trusted certificate authority**, and save.
3. Press **Build skill** and wait for it to finish.
4. In the **Test** tab, change **Off** to **Development**.

## 4. Run it

```sh
npm start
```

Say "Alexa, open maple player" to your Echo. You should hear clicks once a second. If Alexa doesn't know the skill, check steps 1 and 3.

No Echo? Type `open maple player` in the console's **Test** tab. It plays there too. The Alexa app on a phone says the skill isn't supported.

To control an Echo from this computer, open http://localhost:3101, sign in to Amazon, and pick it from the list.

1. Press **Play**, then try the other buttons. The four pause buttons each work differently.
2. Run **Test audio formats** and **Skip 10 times**.

## 5. Try the native music skill

This second skill makes Maple a music service, like Spotify is. It should skip faster and work with speaker groups. It's harder to set up, and Amazon may only allow it on US accounts.

Keep the test and `tailscale funnel` running. In another window, sign in to Amazon's setup tool with the same account. Say no if it asks about linking AWS:

```sh
npx ask configure
```

Then set it up:

```sh
npm run native
```

It waits while Alexa learns the test playlist, which took about 16 minutes for us. If it stops early, run it again and it carries on.

1. Say "Alexa, ask maple music to play the metronome test playlist", or press **Play** under **Native music skill** on the test page.
   The console's **Test** tab works for this one too.
2. Try the other buttons, then **Skip 10 times**. Compare its times with the first skill's.
3. Press **Change the next song, then skip**.

If Alexa stops finding the playlist after a few hours, run `npm run native` again.

## 6. Try a group

This needs two Echos and the native music skill.

1. In the Alexa app, make a speaker group with both Echos.
2. On the test page, pick the group and press **Play** under **Native music skill**.
3. Listen, then press the button that matches what you heard.

## Afterwards

- Results are in `data/results.json`.
- Press Ctrl+C in both windows to stop the test and take it off the internet.
- To remove the skills, delete them in the developer console. `npx ask configure` also saves a login in the `.ask` folder in your user folder.
- `data/amazon-login.json` can control your Amazon account's Echos. Delete the `data` folder when you're finished, and never share it.

The native music skill follows what [ma-alexa-music-skill](https://github.com/312-dev/ma-alexa-music-skill) worked out about Amazon's music skills.
