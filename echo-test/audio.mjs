import { execFile } from 'node:child_process';
import { access, mkdir, rename } from 'node:fs/promises';
import { join } from 'node:path';
import { promisify } from 'node:util';
import ffmpeg from 'ffmpeg-static';

const run = promisify(execFile);

export const folder = join(import.meta.dirname, 'data', 'audio');

const click = (pitch) =>
	`aevalsrc=exprs='0.6*sin(2*PI*${pitch}*t)*lt(mod(t,1),0.06)+0.05*sin(2*PI*${pitch / 4}*t)':s=48000`;

const MP3 = ['-c:a', 'libmp3lame', '-b:a', '192k'];

export const tracks = [
	{ id: 'one', title: 'Track one (low clicks)', file: 'one.mp3', seconds: 45, pitch: 660 },
	{ id: 'two', title: 'Track two (high clicks)', file: 'two.mp3', seconds: 45, pitch: 1320 }
].map((track) => ({ ...track, options: MP3 }));

export const extra = { id: 'three', title: 'Track three (very low clicks)', file: 'three.mp3', seconds: 45, pitch: 220, options: MP3 };

export const formats = [
	{ id: 'mp3', title: 'MP3', file: 'format.mp3', options: MP3 },
	{ id: 'aac', title: 'AAC (.m4a)', file: 'format.m4a', options: ['-c:a', 'aac', '-b:a', '192k', '-movflags', '+faststart'] },
	{ id: 'adts', title: 'AAC (.aac)', file: 'format.aac', options: ['-c:a', 'aac', '-b:a', '192k'] },
	{ id: 'opus', title: 'Opus (.opus)', file: 'format.opus', options: ['-c:a', 'libopus', '-b:a', '160k'] },
	{ id: 'webm', title: 'Opus (.webm)', file: 'format.webm', options: ['-c:a', 'libopus', '-b:a', '160k'] },
	{ id: 'vorbis', title: 'Vorbis (.ogg)', file: 'format.ogg', options: ['-c:a', 'libvorbis', '-b:a', '160k'] },
	{ id: 'flac', title: 'FLAC', file: 'format.flac', options: ['-c:a', 'flac'] },
	{ id: 'wav', title: 'WAV', file: 'format.wav', options: ['-c:a', 'pcm_s16le'] }
].map((format) => ({ ...format, seconds: 6, pitch: 880 }));

export const sounds = new Map([...tracks, extra, ...formats].map((sound) => [sound.id, sound]));

export async function makeAudio() {
	await mkdir(folder, { recursive: true });
	for (const size of [108, 512]) {
		const icon = join(folder, `${size}.png`);
		if (await access(icon).then(() => true, () => false)) continue;
		await run(ffmpeg, ['-y', '-v', 'error', '-f', 'lavfi', '-i', `color=c=0xc2542d:s=${size}x${size}`, '-frames:v', '1', icon]);
	}
	for (const { file, seconds, pitch, options } of sounds.values()) {
		const target = join(folder, file);
		if (await access(target).then(() => true, () => false)) continue;
		const partial = join(folder, `partial-${file}`);
		await run(ffmpeg, ['-y', '-v', 'error', '-f', 'lavfi', '-i', click(pitch), '-t', String(seconds), '-ac', '2', ...options, partial]);
		await rename(partial, target);
	}
}
