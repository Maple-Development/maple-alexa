import assert from 'node:assert/strict';
import test from 'node:test';
import { createNative } from '../native.mjs';
import { catalog, manifest, setUp } from '../native-setup.mjs';

function setup() {
	const events = [];
	const native = createNative({
		base: 'https://test.example',
		streamUrl: ({ file }) => `https://test.example/${file}`,
		onEvent: (event) => events.push(event)
	});
	const ask = (namespace, name, payload) => native.handle({ header: { namespace, name }, payload });
	return { native, ask, events };
}

const queue = 'Alexa.Audio.PlayQueue';

test('finds the playlist and starts its first song', () => {
	const { ask } = setup();
	const found = ask('Alexa.Media.Search', 'GetPlayableContent', {});
	assert.equal(found.header.name, 'GetPlayableContent.Response');
	assert.equal(found.payload.content.metadata.type, 'PLAYLIST');
	const { playbackMethod } = ask('Alexa.Media.Playback', 'Initiate', { contentId: found.payload.content.id }).payload;
	assert.equal(playbackMethod.type, 'ALEXA_AUDIO_PLAYER_QUEUE');
	assert.equal(playbackMethod.firstItem.id, '0');
	assert.match(playbackMethod.firstItem.stream.uri, /one\.mp3$/);
	assert.ok(Date.parse(playbackMethod.firstItem.stream.validUntil) > Date.now());
});

test('moves through the queue with either kind of reference', () => {
	const { ask } = setup();
	const next = ask(queue, 'GetNextItem', { currentItemReference: { id: '0' } }).payload;
	assert.equal(next.isQueueFinished, false);
	assert.equal(next.item.id, '1');
	assert.match(next.item.stream.uri, /two\.mp3$/);
	const wrapped = ask(queue, 'GetNextItem', { currentItemReference: { value: { id: '1' } } }).payload;
	assert.equal(wrapped.item.id, '2');
	assert.equal(ask(queue, 'GetPreviousItem', { currentItemReference: { id: '1' } }).payload.item.id, '0');
	assert.equal(ask(queue, 'GetPreviousItem', { currentItemReference: { id: '0' } }).header.name, 'ErrorResponse');
	assert.equal(ask(queue, 'JumpToItem', { targetItemId: '3' }).payload.item.id, '3');
	assert.equal(ask('Alexa.Media.PlayQueue', 'GetView', { currentItemReference: { value: { id: '2' } } }).payload.items[0].id, '2');
});

test('changes what comes next until it starts again', () => {
	const { native, ask } = setup();
	const next = () => ask(queue, 'GetNextItem', { currentItemReference: { id: '0' } }).payload.item.stream.uri;
	native.swap();
	assert.match(next(), /three\.mp3$/);
	ask('Alexa.Media.Playback', 'Initiate', {});
	assert.match(next(), /two\.mp3$/);
});

test('remembers shuffle and loop, and refuses what it does not know', () => {
	const { ask, events } = setup();
	assert.equal(ask('Alexa.Media.PlayQueue', 'SetShuffle', { enable: true }).header.name, 'Response');
	const { controls } = ask('Alexa.Media.Playback', 'Initiate', {}).payload.playbackMethod;
	assert.equal(controls.find(({ name }) => name === 'SHUFFLE').selected, true);
	assert.equal(ask('constructor', 'x').header.name, 'ErrorResponse');
	assert.equal(events.at(-1).error, 'Not supported');
});

function amazon(overrides = {}) {
	const calls = [];
	const answers = {
		'create-skill-for-vendor': '{"skillId":"skill-1"}',
		'get-skill-status': '{"manifest":{"lastUpdateRequest":{"status":"SUCCEEDED"}}}',
		'create-catalog': 'Made it\n{"id":"catalog-1"}',
		'list-uploads-for-catalog': '{"uploads":[{"id":"old","createdDate":"2026-01-01"},{"id":"new","createdDate":"2026-02-01"}]}',
		'get-content-upload-by-id': '{"status":"IN_PROGRESS","ingestionSteps":[{"name":"SLU_MODELING","status":"PENDING"},{"name":"ER_INGESTION","status":"SUCCEEDED"}]}',
		...overrides
	};
	const state = {};
	const run = () =>
		setUp({
			base: 'https://test.example',
			alias: 'maple music',
			state,
			save: async () => {},
			write: async (name) => name,
			say: () => {},
			wait: async () => {},
			ask: async ([, command, ...args]) => {
				calls.push([command, ...args].join(' '));
				const answer = answers[command] ?? '';
				if (answer instanceof Error) throw answer;
				return answer;
			}
		});
	return { calls, state, answers, run };
}

const names = (calls) => calls.map((call) => call.split(' ')[0]);

test('sets everything up in order, then only refreshes', async () => {
	const { calls, state, run } = amazon();
	await run();
	assert.deepEqual(names(calls), [
		'create-skill-for-vendor', 'get-skill-status', 'create-catalog', 'associate-catalog-with-skill', 'upload-catalog',
		'list-uploads-for-catalog', 'get-content-upload-by-id', 'update-skill-manifest', 'get-skill-status',
		'delete-skill-enablement', 'set-skill-enablement'
	]);
	assert.match(calls[2], /--type AMAZON.MusicPlaylist --usage AlexaMusic.Catalog.MusicPlaylist$/);
	assert.match(calls[6], /--upload-id new$/);
	assert.deepEqual(state, { skillId: 'skill-1', catalogId: 'catalog-1', uploaded: true, ready: true });
	calls.length = 0;
	await run();
	assert.deepEqual(names(calls), ['update-skill-manifest', 'get-skill-status', 'delete-skill-enablement', 'set-skill-enablement']);
});

test('carries on after a failure without making anything twice', async () => {
	const { calls, state, answers, run } = amazon({ 'upload-catalog': new Error('Network down') });
	await assert.rejects(run(), /Network down/);
	assert.equal(state.catalogId, 'catalog-1');
	answers['upload-catalog'] = '';
	calls.length = 0;
	await run();
	assert.ok(!names(calls).includes('create-skill-for-vendor') && !names(calls).includes('create-catalog'));
	assert.equal(state.ready, true);
});

test('explains refusals and long waits', async () => {
	const refused = amazon({ 'get-skill-status': '{"manifest":{"lastUpdateRequest":{"status":"FAILED","errors":[{"message":"Bad icon"}]}}}' });
	await assert.rejects(refused.run(), /Bad icon/);
	const playlist = amazon({ 'get-content-upload-by-id': '{"ingestionSteps":[{"name":"ER_INGESTION","status":"FAILED"}]}' });
	await assert.rejects(playlist.run(), /refused the playlist/);
	assert.equal(playlist.state.uploaded, false);
	const slow = amazon({ 'list-uploads-for-catalog': '{"uploads":[]}' });
	await assert.rejects(slow.run(), /still working on the playlist/);
	const disabled = amazon({ 'delete-skill-enablement': new Error('Not enabled') });
	await disabled.run();
});

test('describes the skill and playlist the way Amazon expects', () => {
	const { manifest: skill } = manifest('https://test.example', 'maple music');
	assert.equal(skill.apis.music.endpoint.uri, 'https://test.example/music');
	assert.equal(skill.apis.music.locales['en-US'].aliases[0].name, 'maple music');
	const text = catalog(new Date('2026-12-23T00:00:00Z'));
	assert.ok(text.includes('"version":2.0,'));
	assert.equal(JSON.parse(text).entities[0].lastUpdatedTime, '2026-12-23T00:00:00.000Z');
});
