import { execFile } from 'node:child_process';
import { access, mkdir, readFile, writeFile } from 'node:fs/promises';
import { homedir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { PLAYLIST, PLAYLIST_ID } from './native.mjs';

const here = import.meta.dirname;
const LOCALES = [{ country: 'US', language: 'en' }];

export function manifest(base, alias) {
	const requests = (namespace, version, ...names) => ({
		namespace,
		version,
		requests: names.map((name) => ({ name }))
	});
	return {
		manifest: {
			manifestVersion: '1.0',
			publishingInformation: {
				locales: {
					'en-US': {
						name: 'Maple Music Test',
						summary: 'Tests playing Maple on an Echo.',
						description: 'Tests playing Maple on an Echo as a music service.',
						examplePhrases: [`Alexa, ask ${alias} to play the ${PLAYLIST} playlist`],
						keywords: ['music'],
						smallIconUri: `${base}/icons/108.png`,
						largeIconUri: `${base}/icons/512.png`
					}
				},
				isAvailableWorldwide: false,
				distributionCountries: ['US'],
				distributionMode: 'PRIVATE',
				category: 'STREAMING_SERVICE',
				testingInstructions: 'A private test skill.'
			},
			apis: {
				music: {
					endpoint: { uri: `${base}/music`, sslCertificateType: 'Trusted' },
					interfaces: [
						requests('Alexa.Media.Search', '1.0', 'GetPlayableContent'),
						requests('Alexa.Media.Playback', '1.0', 'Initiate'),
						requests('Alexa.Audio.PlayQueue', '1.0', 'GetNextItem', 'GetPreviousItem', 'JumpToItem'),
						requests('Alexa.Media.PlayQueue', '1.0', 'GetItem', 'GetView', 'SetShuffle', 'SetLoop', 'SetRepeat'),
						requests('Alexa.UserPreference', '2.0', 'ReceiveFeedback')
					],
					locales: {
						'en-US': {
							promptName: 'Maple Music Test',
							aliases: [{ name: alias }],
							features: [{ name: 'EXPLICIT_LANGUAGE_FILTER' }]
						}
					}
				}
			},
			privacyAndCompliance: {
				allowsPurchases: false,
				usesPersonalInfo: false,
				isChildDirected: false,
				isExportCompliant: true,
				containsAds: false,
				locales: { 'en-US': { privacyPolicyUrl: `${base}/privacy`, termsOfUseUrl: `${base}/terms` } }
			}
		}
	};
}

export function catalog(now = new Date()) {
	const body = {
		type: 'AMAZON.MusicPlaylist',
		version: 2,
		locales: LOCALES,
		entities: [
			{
				id: PLAYLIST_ID,
				names: [{ language: 'en', value: PLAYLIST }],
				popularity: { default: 100, overrides: [{ locale: LOCALES[0], value: 100 }] },
				lastUpdatedTime: now.toISOString(),
				locales: LOCALES
			}
		]
	};
	return JSON.stringify(body).replace('"version":2,', '"version":2.0,');
}

function parse(text) {
	const start = text.search(/[[{]/);
	if (start < 0) return {};
	try {
		return JSON.parse(text.slice(start));
	} catch {
		return {};
	}
}

export async function setUp({ ask, base, alias, state, save, write, say, wait }) {
	const smapi = async (...args) => parse(await ask(['smapi', ...args]));

	async function until(what, tries, seconds, check) {
		for (let left = tries; left > 0; left--) {
			if (await check()) return;
			await wait(seconds * 1000);
		}
		throw new Error(`Amazon is still working on ${what}. Run this again in a few minutes.`);
	}

	const accepted = () =>
		until('the skill', 40, 3, async () => {
			const { manifest: result } = await smapi('get-skill-status', '-s', state.skillId);
			const { status, errors } = result?.lastUpdateRequest ?? {};
			if (status === 'FAILED') {
				throw new Error(`Amazon refused the skill: ${errors?.map((error) => error.message).join(' ') || 'no reason given'}`);
			}
			return status === 'SUCCEEDED';
		});

	const file = `file:${await write('native-manifest.json', JSON.stringify(manifest(base, alias), null, '\t'))}`;
	if (!state.skillId) {
		say('Making the skill…');
		const { skillId } = await smapi('create-skill-for-vendor', '--manifest', file);
		if (!skillId) throw new Error('Amazon didn’t say which skill it made. Check the developer console.');
		state.skillId = skillId;
		await save(state);
		await accepted();
	}
	if (!state.catalogId) {
		say('Making the catalog…');
		const { id } = await smapi(
			'create-catalog',
			'--title', 'Maple Music Test',
			'--type', 'AMAZON.MusicPlaylist',
			'--usage', 'AlexaMusic.Catalog.MusicPlaylist'
		);
		if (!id) throw new Error('Amazon didn’t say which catalog it made.');
		state.catalogId = id;
		await save(state);
	}
	if (!state.uploaded) {
		say('Uploading the test playlist…');
		await smapi('associate-catalog-with-skill', '-s', state.skillId, '-c', state.catalogId);
		await ask(['smapi', 'upload-catalog', '-c', state.catalogId, '-f', await write('native-catalog.json', catalog())]);
		state.uploaded = true;
		await save(state);
	}
	if (!state.ready) {
		say('Waiting for Alexa to learn the playlist. This usually takes minutes…');
		await until('the playlist', 60, 15, async () => {
			const { uploads = [] } = await smapi('list-uploads-for-catalog', '-c', state.catalogId);
			const [latest] = uploads.toSorted((a, b) => String(b.createdDate).localeCompare(String(a.createdDate)));
			if (!latest) return false;
			const { ingestionSteps = [] } = await smapi('get-content-upload-by-id', '-c', state.catalogId, '--upload-id', latest.id);
			const { status } = ingestionSteps.find(({ name }) => name === 'ER_INGESTION') ?? {};
			if (status === 'FAILED') {
				state.uploaded = false;
				await save(state);
				throw new Error('Amazon refused the playlist. Run this again to retry.');
			}
			return status === 'SUCCEEDED';
		});
		state.ready = true;
		await save(state);
	}
	say('Turning the skill on…');
	await smapi('update-skill-manifest', '-s', state.skillId, '-g', 'development', '--manifest', file);
	await accepted();
	await smapi('delete-skill-enablement', '-s', state.skillId, '-g', 'development').catch(() => {});
	await smapi('set-skill-enablement', '-s', state.skillId, '-g', 'development');
}

async function main() {
	const base = process.env.PUBLIC_URL?.replace(/\/+$/, '');
	const alias = (process.env.NATIVE_NAME || 'maple music').toLowerCase();
	if (!base?.startsWith('https://')) throw new Error('Fill in PUBLIC_URL in .env first.');
	const reachable = await fetch(`${base}/privacy`, { signal: AbortSignal.timeout(15_000) }).then(({ ok }) => ok, () => false);
	if (!reachable) throw new Error(`Couldn’t reach ${base}. Keep "npm start" and "tailscale funnel 3100" running in other windows.`);
	await access(join(homedir(), '.ask', 'cli_config')).catch(() => {
		throw new Error('Sign in to Amazon’s setup tool first: npx ask configure');
	});

	const data = join(here, 'data');
	const saved = join(data, 'native.json');
	const tool = join(here, 'node_modules', 'ask-cli', 'dist', 'bin', 'ask.js');
	await mkdir(data, { recursive: true });
	await setUp({
		base,
		alias,
		state: await readFile(saved, 'utf8').then(JSON.parse, () => ({})),
		save: (state) => writeFile(saved, JSON.stringify(state, null, '\t')),
		write: async (name, text) => {
			await writeFile(join(data, name), text);
			return `data/${name}`;
		},
		say: console.log,
		wait: (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
		ask: (args) =>
			new Promise((resolve, reject) =>
				execFile(process.execPath, [tool, ...args], { cwd: here, timeout: 180_000 }, (error, stdout, stderr) =>
					error ? reject(new Error((stderr || stdout || error.message).trim().slice(0, 800))) : resolve(stdout)
				)
			)
	});
	console.log(`\nReady. Say "Alexa, ask ${alias} to play the ${PLAYLIST} playlist".`);
	console.log('It can stop working after a few hours. Run this again to fix that.');
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? '').href) {
	await main().catch((error) => {
		console.error(`\n${error.message}`);
		process.exit(1);
	});
}
