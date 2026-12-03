package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// convertToOpusOGG converts any audio file to an Opus OGG file suitable for
// WhatsApp voice notes using ffmpeg. Returns the path of the converted file.
func convertToOpusOGG(input string) (string, error) {
	if _, err := os.Stat(input); err != nil {
		return "", fmt.Errorf("input file not found: %v", err)
	}
	output := strings.TrimSuffix(input, filepath.Ext(input)) + ".ogg"
	cmd := exec.Command("ffmpeg",
		"-y", "-i", input,
		"-vn", "-map", "a",
		"-c:a", "libopus", "-b:a", "32k", "-ar", "24000",
		output,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("ffmpeg conversion failed (is ffmpeg installed?): %v: %s", err, strings.TrimSpace(string(out)))
	}
	return output, nil
}

// analyzeOggOpus extracts the duration (seconds) of an Ogg Opus file from its
// granule positions and generates a synthetic 64-byte waveform.
func analyzeOggOpus(data []byte) (duration uint32, waveform []byte, err error) {
	if len(data) < 4 || string(data[0:4]) != "OggS" {
		return 0, nil, fmt.Errorf("not a valid Ogg file (missing OggS signature)")
	}

	var lastGranule uint64
	var sampleRate uint32 = 48000 // default Opus sample rate
	var preSkip uint16
	var foundOpusHead bool

	for i := 0; i < len(data); {
		if i+27 >= len(data) {
			break
		}
		if string(data[i:i+4]) != "OggS" {
			i++
			continue
		}

		granulePos := binary.LittleEndian.Uint64(data[i+6 : i+14])
		pageSeqNum := binary.LittleEndian.Uint32(data[i+18 : i+22])
		numSegments := int(data[i+26])

		if i+27+numSegments >= len(data) {
			break
		}
		segmentTable := data[i+27 : i+27+numSegments]

		pageSize := 27 + numSegments
		for _, segLen := range segmentTable {
			pageSize += int(segLen)
		}

		// OpusHead lives in the first pages; it carries sample rate and pre-skip.
		if !foundOpusHead && pageSeqNum <= 1 {
			pageData := data[i : i+pageSize]
			if headPos := bytes.Index(pageData, []byte("OpusHead")); headPos >= 0 && headPos+16 <= len(pageData) {
				preSkip = binary.LittleEndian.Uint16(pageData[headPos+10 : headPos+12])
				sampleRate = binary.LittleEndian.Uint32(pageData[headPos+12 : headPos+16])
				foundOpusHead = true
			}
		}

		if granulePos != 0 {
			lastGranule = granulePos
		}
		i += pageSize
	}

	if lastGranule > 0 {
		durationSeconds := float64(lastGranule-uint64(preSkip)) / float64(sampleRate)
		duration = uint32(math.Ceil(durationSeconds))
	} else {
		duration = uint32(float64(len(data)) / 2000.0) // rough fallback estimate
	}
	if duration < 1 {
		duration = 1
	} else if duration > 300 {
		duration = 300
	}

	return duration, placeholderWaveform(duration), nil
}

// placeholderWaveform generates a 64-byte waveform for voice notes with a
// natural-looking multi-sine pattern. WhatsApp displays this during playback.
func placeholderWaveform(duration uint32) []byte {
	const waveformLength = 64
	waveform := make([]byte, waveformLength)

	rng := rand.New(rand.NewPCG(uint64(duration), uint64(duration)))
	baseAmplitude := 35.0
	frequencyFactor := float64(minInt(int(duration), 120)) / 30.0

	for i := range waveform {
		pos := float64(i) / float64(waveformLength)

		val := baseAmplitude * math.Sin(pos*math.Pi*frequencyFactor*8)
		val += (baseAmplitude / 2) * math.Sin(pos*math.Pi*frequencyFactor*16)
		val += (rng.Float64() - 0.5) * 15
		val *= 0.7 + 0.3*math.Sin(pos*math.Pi) // fade in/out
		val += 50                              // voice baseline

		if val < 0 {
			val = 0
		} else if val > 100 {
			val = 100
		}
		waveform[i] = byte(val)
	}
	return waveform
}

func minInt(x, y int) int {
	if x < y {
		return x
	}
	return y
}
