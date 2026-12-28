import { randomBytes } from 'node:crypto';
import { createReadStream } from 'node:fs';
import { mkdir, readFile, stat, writeFile } from 'node:fs/promises';
import http from 'node:http';
import { extname, join } from 'node:path';
import adapter from 'ask-sdk-express-adapter';
import { folder, formats, makeAudio, sounds, tracks } from './audio.mjs';
import { createEchos } from './echo.mjs';
import { createNative, PLAYLIST } from './native.mjs';
import { createSkill } from './skill.mjs';

const PUBLIC_PORT = 3100;
const PAGE_PORT = 3101;
const { PUBLIC_URL, SKILL_ID, AMAZON_PAGE = 'amazon.com', NATIVE_NAME } = process.env;
if (!PUBLIC_URL?.startsWith('https://') || !SKILL_ID?.startsWith('amzn1.ask.skill.')) {
	console.error('Fill in PUBLIC_URL and SKILL_ID in .env first. The README explains both.');
	process.exit(1);
}

const TYPES = {
	'.mp3': 'audio/mpeg',
	'.m4a': 'audio/mp4',
	'.aac': 'audio/aac',
	'.opus': 'audio/ogg',
	'.ogg': 'audio/ogg',
	'.webm': 'audio/webm',
	'.flac': 'audio/flac',
	'.wav': 'audio/wav'
};
const COMMANDS = {
	open: 'open maple player',
	update: 'ask maple player to update'
};
const nativeCommand = `ask ${(NATIVE_NAME || 'maple music').toLowerCase()} to play the ${PLAYLIST} playlist`;
const PAGES = {
	'/privacy': 'This private test skill doesn’t collect anything.',
	'/terms': 'This is a private test skill.'
};
const key = randomBytes(24).toString('hex');
const base = PUBLIC_URL.replace(/\/+$/, '');
const events = [];
const listeners = new Set();
const results = { startedAt: new Date().toISOString(), formats: {}, timings: [], group: null };

function record(event) {
	const entry = { at: Date.now(), ...event };
	events.push(entry);
	if (events.length > 500) events.shift();
	for (const listener of listeners) listener(entry);
	console.log(new Date(entry.at).toISOString().slice(11, 23), event.type, event.device ?? '', event.sound ?? '', event.error ?? '');
	return entry;
}

function waitFor(match, ms) {
	return new Promise((resolve) => {
		const done = (entry) => {
			clearTimeout(timer);
			listeners.delete(listener);
			resolve(entry);
		};
		const listener = (entry) => match(entry) && done(entry);
		const timer = setTimeout(done, ms, null);
		listeners.add(listener);
	});
}

const save = async () => {
	await mkdir(join(import.meta.dirname, 'data'), { recursive: true });
	await writeFile(join(import.meta.dirname, 'data', 'results.json'), JSON.stringify(results, null, '\t'));
};

const streamUrl = ({ file }) => `${base}/audio/${key}/${file}`;
const native = createNative({ base, streamUrl, onEvent: record });
const skill = createSkill({
	skillId: SKILL_ID,
	streamUrl,
	onEvent: record
});
const echos = createEchos({ amazonPage: AMAZON_PAGE, onEvent: record });
const signature = new adapter.SkillRequestSignatureVerifier();
const verifiers = { '/alexa': [signature, new adapter.TimestampVerifier()], '/music': [signature] };

async function read(request, limit = 200_000) {
	const chunks = [];
	let size = 0;
	for await (const chunk of request) {
		size += chunk.length;
		if (size > limit) throw new Error('Too large.');
		chunks.push(chunk);
	}
	return Buffer.concat(chunks).toString('utf8');
}

function send(response, status, body, type = 'application/json') {
	response.writeHead(status, { 'content-type': type, 'cache-control': 'no-store' });
	response.end(typeof body === 'string' ? body : JSON.stringify(body));
}

async function sendAudio(request, response, name) {
	const sound = [...sounds.values()].find(({ file }) => file === name);
	if (!sound) return send(response, 404, 'Not found', 'text/plain');
	const path = join(folder, sound.file);
	const { size } = await stat(path);
	const range = request.headers.range?.match(/^bytes=(\d+)-(\d*)$/);
	const start = range ? Number(range[1]) : 0;
	const end = Math.min(range?.[2] ? Number(range[2]) : size - 1, size - 1);
	if (start > end) {
		response.writeHead(416, { 'content-range': `bytes */${size}` });
		return response.end();
	}
	record({ type: 'Audio requested', sound: sound.id });
	response.writeHead(range ? 206 : 200, {
		'content-type': TYPES[extname(sound.file)],
		'content-length': end - start + 1,
		'accept-ranges': 'bytes',
		...(range ? { 'content-range': `bytes ${start}-${end}/${size}` } : {})
	});
	if (request.method === 'HEAD') return response.end();
	createReadStream(path, { start, end }).on('error', () => response.destroy()).pipe(response);
}

const publicServer = http.createServer(async (request, response) => {
	try {
		const { pathname } = new URL(request.url, base);
		if (request.method === 'POST' && Object.hasOwn(verifiers, pathname)) {
			const body = await read(request);
			try {
				await Promise.all(verifiers[pathname].map((verifier) => verifier.verify(body, request.headers)));
			} catch {
				record({ type: 'Refused an unsigned request' });
				return send(response, 400, { error: 'Not signed by Alexa.' });
			}
			return send(response, 200, (pathname === '/music' ? native : skill).handle(JSON.parse(body)));
		}
		if (request.method === 'GET' && Object.hasOwn(PAGES, pathname)) {
			return send(response, 200, PAGES[pathname], 'text/plain; charset=utf-8');
		}
		const icon = pathname.match(/^\/icons\/(108|512)\.png$/);
		if (request.method === 'GET' && icon) {
			response.writeHead(200, { 'content-type': 'image/png' });
			return response.end(await readFile(join(folder, `${icon[1]}.png`)));
		}
		const [, area, given, name] = pathname.split('/');
		if (['GET', 'HEAD'].includes(request.method) && area === 'audio' && given === key) {
			return await sendAudio(request, response, name);
		}
		send(response, 404, 'Not found', 'text/plain');
	} catch (error) {
		record({ type: 'Request failed', error: error.message });
		if (response.headersSent) response.destroy();
		else send(response, 400, { error: 'Bad request.' });
	}
});

async function timed(name, serial, match, command, ms = 15_000) {
	const started = record({ type: `Pressed ${name}` }).at;
	const asked = waitFor(({ type }) => /^(LaunchRequest$|PlaybackController|Alexa\.)|Intent$/.test(type), ms);
	const said = waitFor(playing, ms);
	const fetched = waitFor(({ type }) => type === 'Audio requested', ms);
	const finished = waitFor(match, ms);
	let sentAfter = null;
	try {
		await command();
		sentAfter = Date.now() - started;
	} catch (error) {
		record({ type: 'Amazon refused the command', error: error.message });
		return { name, ok: false, error: error.message };
	}
	const end = await finished;
	const after = async (event, wait) => {
		const entry = await Promise.race([event, new Promise((resolve) => setTimeout(resolve, wait, null))]);
		return entry ? entry.at - started : null;
	};
	const timing = {
		name,
		ok: !!end && !end.type.endsWith('PlaybackFailed'),
		commandAccepted: sentAfter,
		skillAsked: await after(asked, 0),
		audioRequested: await after(fetched, 0),
		amazonPlaying: await after(said, 0),
		done: end ? end.at - started : null,
		error: end?.error
	};
	results.timings.push(timing);
	await save();
	return timing;
}

const started = (sound) => ({ type, sound: playing }) =>
	/Playback(Started|Failed)$/.test(type) && (!sound || playing === sound);
const playing = ({ type }) => type === 'Amazon says PLAYING' || type === 'Amazon says the song changed';
const quieted = ({ type }) => /^Amazon says (?!PLAYING|the song|volume)/.test(type);
const stopped = ({ type }) => type.endsWith('PlaybackStopped');

const actions = {
	play: ({ serial, sound = tracks[0].id, how = 'open' }) => {
		skill.want('play', sound);
		return timed(`play (${how})`, serial, started(sound), () => echos.text(serial, COMMANDS[how]));
	},
	next: ({ serial, how = 'open' }) => {
		skill.want('next');
		const send = how === 'media' ? () => echos.media(serial, 'next') : () => echos.text(serial, COMMANDS[how]);
		return timed(`next (${how})`, serial, started(), send);
	},
	resume: ({ serial, how = 'open' }) => {
		skill.want('resume');
		return timed(`resume (${how})`, serial, started(), () => echos.text(serial, COMMANDS[how]));
	},
	pause: ({ serial, how }) => {
		const ways = {
			skill: () => (skill.want('stop'), echos.text(serial, COMMANDS.open)),
			voice: () => echos.text(serial, 'pause'),
			media: () => echos.media(serial, 'pause'),
			stop: () => echos.stop(serial)
		};
		return timed(`pause (${how})`, serial, stopped, ways[how]);
	},
	nativePlay: ({ serial }) => {
		const speaker = echos.speaker(serial);
		return timed('native play', serial, playing, () => echos.text(speaker.serial, nativeCommand + speaker.target), 25_000);
	},
	nativeNext: ({ serial }) => timed('native next', serial, playing, () => echos.media(serial, 'next')),
	nativeResume: ({ serial }) => timed('native resume', serial, playing, () => echos.media(serial, 'play')),
	nativePause: ({ serial }) => timed('native pause', serial, quieted, () => echos.media(serial, 'pause')),
	nativeSwap: async ({ serial }) => {
		native.swap();
		const timing = await timed('native changed queue', serial, ({ type, sound }) => type === 'Audio requested' && sound === 'three', () => echos.media(serial, 'next'));
		results.queueChange = timing.ok ? 'works straight away' : 'the old next song played';
		await save();
		return timing;
	},
	volume: async ({ serial, level }) => {
		await echos.volume(serial, level);
		return { name: `volume ${level}`, ok: true };
	},
	formats: async ({ serial }) => {
		for (const { id, title } of formats) {
			const ended = waitFor(({ type, sound }) => sound === id && /Playback(Finished|NearlyFinished|Failed)$/.test(type), 30_000);
			const { ok, error } = await actions.play({ serial, sound: id });
			const end = ok ? await ended : null;
			const works = ok && !!end && !end.type.endsWith('Failed');
			results.formats[id] = { title, works, error: error ?? end?.error ?? (works ? undefined : 'Nothing played.') };
			await save();
			await new Promise((resolve) => setTimeout(resolve, 3000));
		}
		return { name: 'formats', ok: true };
	},
	skips: async ({ serial, native: isNative, count = 10 }) => {
		let worked = 0;
		for (let n = 0; n < count; n++) {
			if ((await (isNative ? actions.nativeNext : actions.next)({ serial })).ok) worked++;
			await new Promise((resolve) => setTimeout(resolve, 4000));
		}
		results[isNative ? 'nativeSkips' : 'skips'] = { worked, count };
		await save();
		return { name: 'skips', ok: worked === count, worked, count };
	},
	group: async ({ answer }) => {
		results.group = String(answer).slice(0, 200);
		await save();
		return { name: 'group', ok: true };
	}
};

let busy = null;

const pageServer = http.createServer(async (request, response) => {
	const host = `localhost:${PAGE_PORT}`;
	const { origin } = request.headers;
	if (request.headers.host !== host || (origin && origin !== `http://${host}`)) {
		return send(response, 403, 'Open this at http://localhost:3101', 'text/plain');
	}
	try {
		if (request.method === 'GET' && request.url === '/') {
			return send(response, 200, await readFile(join(import.meta.dirname, 'page.html'), 'utf8'), 'text/html; charset=utf-8');
		}
		if (request.method === 'GET' && request.url === '/state') {
			return send(response, 200, {
				...echos.status,
				busy,
				echos: echos.status.signedIn ? echos.list() : [],
				events: events.slice(-60),
				results
			});
		}
		const name = request.url.slice('/do/'.length);
		if (request.method === 'POST' && request.url.startsWith('/do/') && Object.hasOwn(actions, name)) {
			if (request.headers['content-type'] !== 'application/json') return send(response, 415, { error: 'Send JSON.' });
			if (busy) return send(response, 409, { error: `Still working on ${busy}.` });
			busy = name;
			try {
				return send(response, 200, await actions[name](JSON.parse(await read(request))));
			} finally {
				busy = null;
			}
		}
		send(response, 404, 'Not found', 'text/plain');
	} catch (error) {
		send(response, 500, { error: error.message });
	}
});

console.log('Making the test sounds…');
await makeAudio();
publicServer.listen(PUBLIC_PORT, '127.0.0.1');
pageServer.listen(PAGE_PORT, '127.0.0.1', () => {
	console.log(`Open http://localhost:${PAGE_PORT} in your browser.`);
	console.log(`Alexa reaches this at ${base}/alexa`);
});
await echos.connect();

process.on('SIGINT', () => {
	echos.close();
	process.exit(0);
});
