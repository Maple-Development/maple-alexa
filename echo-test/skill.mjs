import { sounds, tracks } from './audio.mjs';

const quiet = { version: '1.0', response: { shouldEndSession: true } };
const empty = { version: '1.0', response: {} };

export function createSkill({ skillId, streamUrl, onEvent = () => {} }) {
	const players = new Map();
	let wanted = null;
	let count = 0;

	function player(deviceId) {
		if (!players.has(deviceId)) players.set(deviceId, { sound: null, offset: 0 });
		return players.get(deviceId);
	}

	function play(deviceId, id, offset = 0, previous) {
		const sound = sounds.get(id);
		const token = `${id}:${++count}`;
		if (!previous) Object.assign(player(deviceId), { sound: id, offset });
		return {
			version: '1.0',
			response: {
				shouldEndSession: previous ? undefined : true,
				directives: [
					{
						type: 'AudioPlayer.Play',
						playBehavior: previous ? 'ENQUEUE' : 'REPLACE_ALL',
						audioItem: {
							stream: {
								url: streamUrl(sound),
								token,
								offsetInMilliseconds: offset,
								...(previous ? { expectedPreviousToken: previous } : {})
							},
							metadata: { title: sound.title, subtitle: 'Maple Echo test' }
						}
					}
				]
			}
		};
	}

	const stop = {
		version: '1.0',
		response: { shouldEndSession: true, directives: [{ type: 'AudioPlayer.Stop' }] }
	};

	function step(deviceId, by) {
		const at = tracks.findIndex(({ id }) => id === player(deviceId).sound);
		return tracks[(at + by + tracks.length) % tracks.length].id;
	}

	function update(deviceId) {
		if (!wanted) return undefined;
		const { action, sound, offset } = wanted;
		wanted = null;
		if (action === 'stop') return stop;
		if (action === 'next') return play(deviceId, step(deviceId, 1));
		if (action === 'resume') {
			const { sound: last, offset: at } = player(deviceId);
			return play(deviceId, last ?? tracks[0].id, at);
		}
		return play(deviceId, sound, offset);
	}

	function say(text) {
		return {
			version: '1.0',
			response: { shouldEndSession: true, outputSpeech: { type: 'PlainText', text } }
		};
	}

	function answer(request, context, deviceId) {
		const { type } = request;
		if (type === 'LaunchRequest') return update(deviceId) ?? play(deviceId, tracks[0].id);
		if (type === 'PlaybackController.NextCommandIssued') return play(deviceId, step(deviceId, 1));
		if (type === 'PlaybackController.PreviousCommandIssued') return play(deviceId, step(deviceId, -1));
		if (type === 'PlaybackController.PauseCommandIssued') return stop;
		if (type === 'PlaybackController.PlayCommandIssued') {
			const { sound, offset } = player(deviceId);
			return play(deviceId, sound ?? tracks[0].id, offset);
		}
		if (type === 'IntentRequest') {
			const { name } = request.intent;
			if (name === 'UpdateIntent') return update(deviceId) ?? say('Press a button on the test page first.');
			if (name === 'AMAZON.ResumeIntent') {
				const { sound, offset } = player(deviceId);
				return update(deviceId) ?? play(deviceId, sound ?? tracks[0].id, offset);
			}
			if (name === 'AMAZON.NextIntent') return play(deviceId, step(deviceId, 1));
			if (name === 'AMAZON.PreviousIntent') return play(deviceId, step(deviceId, -1));
			if (name === 'AMAZON.HelpIntent') return say('This tests how Maple can play on an Echo.');
			player(deviceId).offset = context.AudioPlayer?.offsetInMilliseconds ?? player(deviceId).offset;
			return stop;
		}
		if (type.startsWith('AudioPlayer.')) {
			const [id] = (request.token ?? '').split(':');
			if (type.endsWith('PlaybackStarted') && sounds.has(id)) player(deviceId).sound = id;
			if (type.endsWith('PlaybackStopped')) player(deviceId).offset = request.offsetInMilliseconds ?? 0;
			if (type.endsWith('PlaybackNearlyFinished') && tracks.some((track) => track.id === id)) {
				return play(deviceId, step(deviceId, 1), 0, request.token);
			}
			return empty;
		}
		return type === 'SessionEndedRequest' || type.startsWith('System.') ? empty : quiet;
	}

	return {
		want(action, sound = tracks[0].id, offset = 0) {
			wanted = { action, sound, offset };
		},
		handle(envelope) {
			const { application, device } = envelope.context.System;
			if (application.applicationId !== skillId) throw new Error('This request is for another skill.');
			const { request, context } = envelope;
			onEvent({
				type: request.type === 'IntentRequest' ? request.intent.name : request.type,
				device: device.deviceId.slice(-6),
				sound: request.token?.split(':')[0],
				offset: request.offsetInMilliseconds,
				error: request.error?.message ?? request.error?.type ?? request.reason
			});
			return answer(request, context, device.deviceId);
		}
	};
}
