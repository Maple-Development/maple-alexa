import { randomUUID } from 'node:crypto';
import { sounds, tracks } from './audio.mjs';

export const PLAYLIST = 'metronome test';
export const PLAYLIST_ID = 'playlist.metronome-test';

const HOUR = 60 * 60 * 1000;
const label = (text) => ({ speech: { type: 'PLAIN_TEXT', text }, display: text });

function message(namespace, name, payload, payloadVersion = '1.0') {
	return { header: { messageId: randomUUID(), namespace, name, payloadVersion }, payload };
}

export function createNative({ base, streamUrl, onEvent = () => {} }) {
	let swapped = false;
	const modes = { shuffle: false, loop: false, repeat: 'OFF' };
	const art = {
		sources: [
			{ url: `${base}/icons/512.png`, size: 'X_LARGE', widthPixels: 512, heightPixels: 512 },
			{ url: `${base}/icons/108.png`, size: 'SMALL', widthPixels: 108, heightPixels: 108 }
		]
	};

	function item(index) {
		const sound = swapped ? sounds.get('three') : tracks[index % tracks.length];
		return {
			id: String(index),
			playbackInfo: { type: 'DEFAULT' },
			metadata: {
				type: 'TRACK',
				name: label(sound.title),
				art,
				authors: [{ name: label('Maple Echo test') }]
			},
			durationInMilliseconds: sound.seconds * 1000,
			controls: [
				{ type: 'COMMAND', name: 'NEXT', enabled: true },
				{ type: 'COMMAND', name: 'PREVIOUS', enabled: index > 0 },
				{ type: 'ADJUST', name: 'SEEK_POSITION', enabled: true }
			],
			rules: { feedbackEnabled: false },
			stream: {
				id: `stream-${sound.id}`,
				uri: streamUrl(sound),
				offsetInMilliseconds: 0,
				validUntil: new Date(Date.now() + 6 * HOUR).toISOString()
			}
		};
	}

	function controls() {
		return [
			{ type: 'TOGGLE', name: 'SHUFFLE', enabled: true, selected: modes.shuffle },
			{ type: 'TOGGLE', name: 'LOOP', enabled: true, selected: modes.loop },
			{ type: 'CYCLE', name: 'REPEAT', enabled: true, value: { status: modes.repeat } }
		];
	}

	function indexOf(reference) {
		const { id } = reference?.value ?? reference ?? {};
		return Math.max(Number.parseInt(id, 10) || 0, 0);
	}

	const done = (version = '3.0') => message('Alexa', 'Response', {}, version);

	const answers = {
		'Alexa.Media.Search.GetPlayableContent': () =>
			message('Alexa.Media.Search', 'GetPlayableContent.Response', {
				content: { id: PLAYLIST_ID, metadata: { type: 'PLAYLIST', name: label('Metronome test'), art } }
			}),
		'Alexa.Media.Playback.Initiate': () => {
			swapped = false;
			return message('Alexa.Media.Playback', 'Initiate.Response', {
				playbackMethod: {
					type: 'ALEXA_AUDIO_PLAYER_QUEUE',
					id: randomUUID(),
					controls: controls(),
					rules: { feedback: { type: 'PREFERENCE', enabled: false } },
					firstItem: item(0)
				}
			});
		},
		'Alexa.Audio.PlayQueue.GetNextItem': ({ currentItemReference }) =>
			message('Alexa.Audio.PlayQueue', 'GetNextItem.Response', {
				isQueueFinished: false,
				item: item(indexOf(currentItemReference) + 1)
			}),
		'Alexa.Audio.PlayQueue.GetPreviousItem': ({ currentItemReference }) => {
			const index = indexOf(currentItemReference) - 1;
			if (index < 0) return refuse('ITEM_NOT_FOUND', 'This is the first song.', 'Alexa.Media', '1.0');
			return message('Alexa.Audio.PlayQueue', 'GetPreviousItem.Response', { item: item(index) });
		},
		'Alexa.Audio.PlayQueue.JumpToItem': ({ targetItemId }) =>
			message('Alexa.Audio.PlayQueue', 'JumpToItem.Response', { item: item(indexOf({ id: targetItemId })) }),
		'Alexa.Media.PlayQueue.GetItem': ({ targetItemReference }) =>
			message('Alexa.Audio.PlayQueue', 'GetItem.Response', { item: item(indexOf(targetItemReference)) }),
		'Alexa.Media.PlayQueue.GetView': ({ currentItemReference }) => {
			const from = indexOf(currentItemReference);
			return message('Alexa.Audio.PlayQueue', 'GetView.Response', {
				queueControls: controls(),
				items: Array.from({ length: 5 }, (_, at) => item(from + at))
			});
		},
		'Alexa.Media.PlayQueue.SetShuffle': ({ enable }) => ((modes.shuffle = !!enable), done()),
		'Alexa.Media.PlayQueue.SetLoop': ({ enable }) => ((modes.loop = !!enable), done()),
		'Alexa.Media.PlayQueue.SetRepeat': ({ mode }) => ((modes.repeat = mode?.status ?? 'OFF'), done()),
		'Alexa.UserPreference.ReceiveFeedback': () => done('2.0')
	};

	function refuse(type, text, namespace = 'Alexa', version = '3.0') {
		return message(namespace, 'ErrorResponse', { type, message: text }, version);
	}

	return {
		swap() {
			swapped = true;
		},
		handle({ header, payload }) {
			const name = `${header?.namespace}.${header?.name}`;
			const answer = Object.hasOwn(answers, name) ? answers[name](payload ?? {}) : null;
			onEvent({ type: name, error: answer ? undefined : 'Not supported' });
			return answer ?? refuse('INVALID_DIRECTIVE', 'Not supported.');
		}
	};
}
