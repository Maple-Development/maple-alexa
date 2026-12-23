package alexa

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Maple-Development/maple-alexa/internal/songs"
)

const (
	sampleRate    = 48_000
	frameSamples  = 1152
	frameSize     = 576
	spareFrames   = 5
	emptyEnd      = frameSize
	maxConverted  = 6
	convertWithin = 10 * time.Minute
)

type Converter struct {
	FFmpeg string
	Folder string

	mu   sync.Mutex
	jobs []*conversion
}

type conversion struct {
	id   string
	path string
	size int64

	known   bool
	mu      sync.Mutex
	written int64
	err     error
	done    bool
	grew    chan struct{}
}

func (c *Converter) Open() error {
	if _, err := exec.LookPath(c.FFmpeg); err != nil {
		return fmt.Errorf("ffmpeg is needed to convert songs: %w", err)
	}
	old, _ := filepath.Glob(filepath.Join(c.Folder, "*.mp3"))
	for _, path := range old {
		_ = os.Remove(path)
	}
	return os.MkdirAll(c.Folder, 0o700)
}

func (c *Converter) Prepare(song songs.Song, path string) {
	if !playable(song) {
		c.start(song, path)
	}
}

func playable(song songs.Song) bool {
	return strings.EqualFold(filepath.Ext(song.File), ".mp3")
}

func (c *Converter) start(song songs.Song, path string) *conversion {
	c.mu.Lock()
	defer c.mu.Unlock()
	if at := slices.IndexFunc(c.jobs, func(job *conversion) bool { return job.id == song.ID }); at >= 0 {
		job := c.jobs[at]
		c.jobs = append(slices.Delete(c.jobs, at, at+1), job)
		if !job.failed() {
			return job
		}
		c.jobs = c.jobs[:len(c.jobs)-1]
	}
	size := int64(0)
	if song.Duration > 0 {
		size = (int64(math.Ceil(song.Duration*sampleRate/frameSamples)) + spareFrames) * frameSize
	}
	job := &conversion{
		id:    song.ID,
		path:  filepath.Join(c.Folder, song.ID+".mp3"),
		size:  size,
		known: size > 0,
		grew:  make(chan struct{}),
	}
	c.jobs = append(c.jobs, job)
	c.forget()
	go func() {
		started := time.Now()
		err := job.run(c.FFmpeg, path)
		job.progress(0, err, true)
		if err != nil {
			slog.Warn("couldn't convert a song", "title", song.Title, "error", err)
			return
		}
		slog.Info("converted a song", "title", song.Title, "took", time.Since(started).Round(time.Millisecond))
	}()
	return job
}

func (c *Converter) forget() {
	extra := len(c.jobs) - maxConverted
	c.jobs = slices.DeleteFunc(c.jobs, func(job *conversion) bool {
		if extra <= 0 || !job.finished() {
			return false
		}
		if err := os.Remove(job.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false
		}
		extra--
		return true
	})
}

func (j *conversion) run(ffmpeg, path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), convertWithin)
	defer cancel()
	file, err := os.Create(j.path)
	if err != nil {
		return err
	}
	defer file.Close()
	command := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-v", "error", "-i", path,
		"-map", "0:a:0", "-map_metadata", "-1", "-ar", fmt.Sprint(sampleRate), "-ac", "2",
		"-c:a", "libmp3lame", "-b:a", "192k", "-write_xing", "0", "-id3v2_version", "0", "-f", "mp3", "pipe:1")
	var problem strings.Builder
	command.Stderr = &problem
	output, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return err
	}
	buffer := make([]byte, 32<<10)
	total := int64(0)
	for {
		read, failed := output.Read(buffer)
		keep := int64(read)
		if j.size > 0 {
			keep = min(keep, j.size-emptyEnd-total)
		}
		if keep > 0 {
			if _, err := file.Write(buffer[:keep]); err != nil {
				cancel()
				_ = command.Wait()
				return err
			}
			total += keep
			if j.size > 0 {
				j.progress(keep, nil, false)
			}
		}
		if failed != nil {
			break
		}
	}
	if err := command.Wait(); err != nil {
		return fmt.Errorf("%w: %.300s", err, problem.String())
	}
	if total == 0 {
		return errors.New("the song is empty")
	}
	if j.size == 0 {
		j.size = total
	}
	return file.Truncate(j.size)
}

func (j *conversion) progress(added int64, err error, done bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.written += added
	j.err, j.done = err, done
	if done && err == nil {
		j.written = j.size
	}
	close(j.grew)
	j.grew = make(chan struct{})
}

func (j *conversion) state() (written int64, err error, done bool, grew chan struct{}) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.written, j.err, j.done, j.grew
}

func (j *conversion) finished() bool {
	_, _, done, _ := j.state()
	return done
}

func (j *conversion) failed() bool {
	_, err, done, _ := j.state()
	return done && err != nil
}

func (j *conversion) wait(ctx context.Context, past int64) error {
	for {
		written, err, done, grew := j.state()
		switch {
		case err != nil:
			return err
		case written > past:
			return nil
		case done:
			return io.EOF
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-grew:
		}
	}
}

type growing struct {
	ctx  context.Context
	job  *conversion
	file *os.File
	at   int64
}

func (c *Converter) Stream(ctx context.Context, song songs.Song, path string) (io.ReadSeekCloser, error) {
	if playable(song) {
		return os.Open(path)
	}
	job := c.start(song, path)
	if err := job.wait(ctx, 0); err != nil {
		return nil, err
	}
	file, err := os.Open(job.path)
	if err != nil {
		return nil, err
	}
	return &growing{ctx: ctx, job: job, file: file}, nil
}

func (g *growing) Read(buffer []byte) (int, error) {
	if g.at >= g.job.size {
		return 0, io.EOF
	}
	if end := g.job.size - emptyEnd; g.job.known && g.at >= end {
		size := min(int64(len(buffer)), g.job.size-g.at)
		clear(buffer[:size])
		g.at += size
		return int(size), nil
	}
	if err := g.job.wait(g.ctx, g.at); err != nil {
		return 0, err
	}
	written, _, _, _ := g.job.state()
	size := min(int64(len(buffer)), written-g.at)
	read, err := g.file.ReadAt(buffer[:size], g.at)
	g.at += int64(read)
	if errors.Is(err, io.EOF) && read > 0 {
		err = nil
	}
	return read, err
}

func (g *growing) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += g.at
	case io.SeekEnd:
		offset += g.job.size
	}
	if offset < 0 {
		return 0, errors.New("can't go before the start")
	}
	g.at = offset
	return offset, nil
}

func (g *growing) Close() error {
	return g.file.Close()
}
