package jukebox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// Tools are the programs the jukebox runs: vgmstream-cli decodes the music of the games (its
// licence is in NOTICE.md), opusenc or FFmpeg makes it a small Opus file. Without an encoder the
// music is kept as WAV, which is bigger.
type Tools struct {
	Vgmstream string
	Opusenc   string
	Ffmpeg    string
}

// Ready tells whether music can be decoded at all.
func (t Tools) Ready() bool { return t.Vgmstream != "" }

func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// FindTools looks for the programs: SLM_VGMSTREAM (the path of vgmstream-cli), a "vgmstream"
// folder next to the program of SLMW, the folder of the program, the PATH, then where Homebrew
// puts them on a Mac (a program opened from the Finder does not have them in its PATH).
func FindTools() Tools {
	var dirs []string
	if p := os.Getenv("SLM_VGMSTREAM"); p != "" {
		dirs = append(dirs, filepath.Dir(p))
	}
	if self, err := os.Executable(); err == nil {
		d := filepath.Dir(self)
		dirs = append(dirs, filepath.Join(d, "vgmstream"), d)
	}
	var later []string
	if runtime.GOOS == "darwin" {
		later = []string{"/opt/homebrew/bin", "/usr/local/bin"}
	}
	find := func(name string) string {
		for _, d := range dirs {
			p := filepath.Join(d, exe(name))
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
		for _, d := range later {
			p := filepath.Join(d, name)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
		return ""
	}
	t := Tools{Vgmstream: find("vgmstream-cli"), Opusenc: find("opusenc"), Ffmpeg: find("ffmpeg")}
	if p := os.Getenv("SLM_VGMSTREAM"); p != "" {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			t.Vgmstream = p
		}
	}
	return t
}

// Stream is one track vgmstream finds in a source (a file of one track, or one subsong of a bank).
type Stream struct {
	Subsong   int     // 1… (0: the file has one track)
	Name      string  // the name the format gives it, if any
	Seconds   float64 // its length, played once
	Loop      bool
	LoopStart float64
	LoopEnd   float64
	Channels  int
	Codec     string
}

type vgmInfo struct {
	SampleRate      int    `json:"sampleRate"`
	Channels        int    `json:"channels"`
	NumberOfSamples int64  `json:"numberOfSamples"`
	Encoding        string `json:"encoding"`
	LoopingInfo     *struct {
		Start int64 `json:"start"`
		End   int64 `json:"end"`
	} `json:"loopingInfo"`
	StreamInfo *struct {
		Index int    `json:"index"`
		Name  string `json:"name"`
		Total int    `json:"total"`
	} `json:"streamInfo"`
}

// maxSubsongs: the tracks of a bank looked at (an FMOD bank of sound effects has thousands)
const maxSubsongs = 400

// Probe asks vgmstream what tracks a file holds.
func (t Tools) Probe(ctx context.Context, file string) ([]Stream, error) {
	if t.Vgmstream == "" {
		return nil, errors.New("vgmstream-cli is not installed")
	}
	// once for the first track; a file of many (a bank) is asked again for all of them
	streams, total, err := t.probe(ctx, file, false)
	if err == nil && total > 1 {
		streams, _, err = t.probe(ctx, file, true)
	}
	if err != nil {
		return nil, err
	}
	if len(streams) == 0 {
		return nil, errors.New("vgmstream finds no track in it")
	}
	return streams, nil
}

func (t Tools) probe(ctx context.Context, file string, all bool) ([]Stream, int, error) {
	args := []string{"-m", "-I"}
	if all {
		args = append(args, "-S", "0")
	}
	cmd := exec.CommandContext(ctx, t.Vgmstream, append(args, file)...)
	cmd.Dir = filepath.Dir(file)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		return nil, 0, fmt.Errorf("vgmstream cannot read it: %w", err)
	}
	var streams []Stream
	total := 0
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() && len(streams) < maxSubsongs {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var v vgmInfo
		if json.Unmarshal(line, &v) != nil || v.SampleRate <= 0 {
			continue
		}
		s := Stream{Seconds: float64(v.NumberOfSamples) / float64(v.SampleRate), Channels: v.Channels, Codec: v.Encoding}
		if v.LoopingInfo != nil && v.LoopingInfo.End > v.LoopingInfo.Start {
			s.Loop = true
			s.LoopStart = float64(v.LoopingInfo.Start) / float64(v.SampleRate)
			s.LoopEnd = float64(v.LoopingInfo.End) / float64(v.SampleRate)
		}
		if v.StreamInfo != nil {
			if v.StreamInfo.Total > total {
				total = v.StreamInfo.Total
			}
			if v.StreamInfo.Total > 1 {
				s.Subsong = v.StreamInfo.Index
			}
			s.Name = cleanName(v.StreamInfo.Name)
		}
		streams = append(streams, s)
	}
	return streams, total, nil
}

var guidSuffix = regexp.MustCompile(`\s*\{[0-9a-fA-F-]{36}\}$`)

// cleanName drops what is not a name: the GUID FMOD adds to some.
func cleanName(s string) string {
	return strings.TrimSpace(guidSuffix.ReplaceAllString(strings.TrimSpace(s), ""))
}

// Render decodes one track to a WAV file: once through its loop and a fade of 5 s (or once, for
// a track without loop), the first stereo pair only (a track of many channels holds several
// versions of the music, one per pair).
func (t Tools) Render(ctx context.Context, file string, s Stream, wav string) error {
	args := []string{"-l", "1", "-f", "5", "-o", wav}
	if s.Subsong > 0 {
		args = append(args, "-s", strconv.Itoa(s.Subsong))
	}
	if s.Channels > 2 {
		args = append(args, "-2", "0")
	}
	args = append(args, file)
	cmd := exec.CommandContext(ctx, t.Vgmstream, args...)
	cmd.Dir = filepath.Dir(file)
	hideWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("vgmstream: %v: %s", err, lastLine(out))
	}
	return nil
}

// Encode makes a WAV an Opus file of 96 kbit/s; it tells the extension of what it made (".opus",
// or ".wav" when there is no encoder: then the WAV is kept as it is).
func (t Tools) Encode(ctx context.Context, wav, base string) (string, error) {
	var cmd *exec.Cmd
	switch {
	case t.Opusenc != "":
		cmd = exec.CommandContext(ctx, t.Opusenc, "--quiet", "--bitrate", "96", wav, base+".opus")
	case t.Ffmpeg != "":
		cmd = exec.CommandContext(ctx, t.Ffmpeg, "-nostdin", "-loglevel", "error", "-y", "-i", wav, "-c:a", "libopus", "-b:a", "96k", base+".opus")
	default:
		if err := os.Rename(wav, base+".wav"); err != nil {
			return "", err
		}
		return ".wav", nil
	}
	hideWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		os.Remove(base + ".opus")
		return "", fmt.Errorf("encoding to Opus: %v: %s", err, lastLine(out))
	}
	return ".opus", nil
}

func lastLine(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
