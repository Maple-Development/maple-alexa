import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { promisify } from 'node:util';
import AlexaRemote from 'alexa-remote2';

const file = join(import.meta.dirname, 'data', 'amazon-login.json');
const SIGN_IN_PORT = 3102;

export function createEchos({ amazonPage, onEvent }) {
	const alexa = new AlexaRemote();
	const status = { signedIn: false, signInUrl: null, error: null };

	alexa.on('cookie', async () => {
		await mkdir(join(import.meta.dirname, 'data'), { recursive: true });
		await writeFile(file, JSON.stringify(alexa.cookieData), { mode: 0o600 });
	});
	alexa.on('ws-audio-player-state-change', ({ deviceSerialNumber, audioPlayerState }) =>
		onEvent({ type: `Amazon says ${audioPlayerState}`, device: alexa.find(deviceSerialNumber)?.accountName })
	);
	for (const event of ['ws-media-change', 'ws-now-playing-updated']) {
		alexa.on(event, ({ deviceSerialNumber } = {}) =>
			onEvent({ type: 'Amazon says the song changed', device: alexa.find(deviceSerialNumber)?.accountName })
		);
	}
	alexa.on('ws-volume-change', ({ deviceSerialNumber, volume }) =>
		onEvent({ type: `Amazon says volume ${volume}`, device: alexa.find(deviceSerialNumber)?.accountName })
	);

	async function connect() {
		const saved = await readFile(file, 'utf8').then(JSON.parse, () => undefined);
		alexa.init(
			{
				cookie: saved,
				formerRegistrationData: saved,
				macDms: saved?.macDms,
				proxyOnly: true,
				proxyOwnIp: 'localhost',
				proxyPort: SIGN_IN_PORT,
				proxyListenBind: '127.0.0.1',
				formerDataStorePath: join(import.meta.dirname, 'data', 'amazon-device.json'),
				amazonPage,
				baseAmazonPage: amazonPage,
				acceptLanguage: 'en-US',
				amazonPageProxyLanguage: 'en_US',
				usePushConnection: true,
				bluetooth: false,
				notifications: false
			},
			(error) => {
				if (error?.message.includes('Please open')) {
					status.signInUrl = `http://localhost:${SIGN_IN_PORT}/`;
					return;
				}
				status.error = error?.message ?? null;
				status.signedIn = !error;
				if (!error) status.signInUrl = null;
			}
		);
	}

	const sequence = promisify(alexa.sendSequenceCommand.bind(alexa));
	const command = promisify(alexa.sendCommand.bind(alexa));

	return {
		status,
		connect,
		list: () =>
			Object.values(alexa.serialNumbers ?? {})
				.map(({ serialNumber, accountName, online, deviceFamily, deviceTypeFriendlyName, clusterMembers, capabilities }) => ({
					plays: capabilities?.includes('AUDIO_PLAYER') ?? false,
					serial: serialNumber,
					name: accountName,
					online,
					model: deviceTypeFriendlyName ?? deviceFamily,
					group: deviceFamily === 'WHA' || (clusterMembers?.length ?? 0) > 0
				}))
				.sort((a, b) => b.plays - a.plays || a.name.localeCompare(b.name)),
		speaker(serial) {
			const device = alexa.find(serial);
			if (!device?.clusterMembers?.length) return { serial, target: '' };
			const members = device.clusterMembers.map((member) => alexa.find(member)).filter(Boolean);
			const member = members.find(({ online }) => online) ?? members[0];
			return { serial: member?.serialNumber ?? serial, target: ` on ${device.accountName}` };
		},
		text: (serial, words) => sequence(serial, 'textCommand', words),
		stop: (serial) => sequence(serial, 'deviceStop'),
		volume: (serial, level) => sequence(serial, 'volume', level),
		media: (serial, name) => command(serial, name, undefined),
		close: () => alexa.stop()
	};
}
