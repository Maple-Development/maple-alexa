import assert from 'node:assert/strict';
import test from 'node:test';
import { createSkill } from '../skill.mjs';

const skillId = 'amzn1.ask.skill.test';

function setup() {
	const events = [];
	const skill = createSkill({
		skillId,
		streamUrl: ({ file }) => `https://test.example/${file}`,
		onEvent: (event) => events.push(event)
	});
	const ask = (request, { applicationId = skillId, deviceId = 'echo-123456', AudioPlayer } = {}) =>
		skill.handle({ request, context: { AudioPlayer, System: { application: { applicationId }, device: { deviceId } } } });
	const intent = (name, options) => ask({ type: 'IntentRequest', intent: { name } }, options);
	return { skill, ask, intent, events };
}

const directive = ({ response }) => response.directives?.[0];
const stream = (answer) => directive(answer)?.audioItem.stream;

test('plays what was asked for once, then the first track', () => {
	const { skill, ask } = setup();
	skill.want('play', 'two');
	const answer = ask({ type: 'LaunchRequest' });
	assert.equal(directive(answer).playBehavior, 'REPLACE_ALL');
	assert.equal(stream(answer).url, 'https://test.example/two.mp3');
	assert.equal(answer.response.outputSpeech, undefined);
	assert.match(stream(ask({ type: 'LaunchRequest' })).url, /one\.mp3$/);
});

test('refuses requests for other skills', () => {
	const { ask } = setup();
	assert.throws(() => ask({ type: 'LaunchRequest' }, { applicationId: 'someone-else' }));
});

test('pauses, then resumes at the same place', () => {
	const { skill, ask, intent } = setup();
	skill.want('play', 'one');
	const { token } = stream(ask({ type: 'LaunchRequest' }));
	ask({ type: 'AudioPlayer.PlaybackStarted', token, offsetInMilliseconds: 0 });
	assert.equal(directive(intent('AMAZON.PauseIntent', { AudioPlayer: { offsetInMilliseconds: 4000 } })).type, 'AudioPlayer.Stop');
	ask({ type: 'AudioPlayer.PlaybackStopped', token, offsetInMilliseconds: 4200 });
	const resumed = stream(intent('AMAZON.ResumeIntent'));
	assert.equal(resumed.offsetInMilliseconds, 4200);
	assert.match(resumed.url, /one\.mp3$/);
});

test('queues the next track behind the current one', () => {
	const { ask } = setup();
	const token = 'one:7';
	ask({ type: 'AudioPlayer.PlaybackStarted', token });
	const answer = ask({ type: 'AudioPlayer.PlaybackNearlyFinished', token });
	assert.equal(directive(answer).playBehavior, 'ENQUEUE');
	assert.equal(stream(answer).expectedPreviousToken, token);
	assert.match(stream(answer).url, /two\.mp3$/);
	assert.equal(answer.response.shouldEndSession, undefined);
});

test('answers the real next, previous, pause and play buttons', () => {
	const { ask } = setup();
	const press = (name) => ask({ type: `PlaybackController.${name}CommandIssued` });
	ask({ type: 'AudioPlayer.PlaybackStarted', token: 'one:1' });
	assert.match(stream(press('Next')).url, /two\.mp3$/);
	assert.match(stream(press('Previous')).url, /one\.mp3$/);
	assert.equal(directive(press('Pause')).type, 'AudioPlayer.Stop');
	ask({ type: 'AudioPlayer.PlaybackStopped', token: 'one:2', offsetInMilliseconds: 900 });
	assert.equal(stream(press('Play')).offsetInMilliseconds, 900);
	assert.equal(press('Play').response.outputSpeech, undefined);
});

test('does not queue anything after a format sample', () => {
	const { ask } = setup();
	assert.deepEqual(ask({ type: 'AudioPlayer.PlaybackNearlyFinished', token: 'opus:1' }).response, {});
});

test('keeps each Echo separate and reports failures', () => {
	const { ask, intent, events } = setup();
	ask({ type: 'AudioPlayer.PlaybackStarted', token: 'one:1' }, { deviceId: 'kitchen-aaaaaa' });
	ask({ type: 'AudioPlayer.PlaybackStarted', token: 'two:1' }, { deviceId: 'bedroom-bbbbbb' });
	assert.match(stream(intent('AMAZON.NextIntent', { deviceId: 'kitchen-aaaaaa' })).url, /two\.mp3$/);
	assert.match(stream(intent('AMAZON.NextIntent', { deviceId: 'bedroom-bbbbbb' })).url, /one\.mp3$/);
	ask({ type: 'AudioPlayer.PlaybackFailed', token: 'opus:2', error: { type: 'MEDIA_ERROR_UNKNOWN', message: 'Cannot decode' } });
	assert.deepEqual(events.at(-1), { type: 'AudioPlayer.PlaybackFailed', device: '123456', sound: 'opus', offset: undefined, error: 'Cannot decode' });
});
