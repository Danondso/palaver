package tui

import (
	"testing"
	"time"
)

const tick = 100 * time.Millisecond // audioLevelTickInterval

// runChunker feeds levels to a fresh chunker at one reading per tick and
// returns the ticks (0-based) at which it cut a chunk.
func runChunker(levels []float64) []int {
	t0 := time.Unix(0, 0)
	var c pauseChunker
	c.reset(t0)
	var cuts []int
	for i, l := range levels {
		if c.observe(t0.Add(time.Duration(i+1)*tick), l) {
			cuts = append(cuts, i)
		}
	}
	return cuts
}

func repeat(level float64, n int) []float64 {
	s := make([]float64, n)
	for i := range s {
		s[i] = level
	}
	return s
}

func concat(parts ...[]float64) []float64 {
	var s []float64
	for _, p := range parts {
		s = append(s, p...)
	}
	return s
}

func TestChunkerCutsAfterPauseFollowingSpeech(t *testing.T) {
	// 0.5 s quiet, 1.5 s speech (ticks 5–19), then quiet.
	cuts := runChunker(concat(repeat(0.002, 5), repeat(0.1, 15), repeat(0.002, 20)))
	// Last speech at tick 19; cut once 600 ms (6 ticks) of quiet have passed.
	if len(cuts) == 0 || cuts[0] != 25 {
		t.Errorf("cuts = %v, want first cut at tick 25", cuts)
	}
}

func TestChunkerDoesNotCutShortDipsInSpeech(t *testing.T) {
	// Speech with 300 ms gaps between words, for 5 s.
	var levels []float64
	for range 10 {
		levels = append(levels, concat(repeat(0.1, 2), repeat(0.003, 3))...)
	}
	if cuts := runChunker(levels); len(cuts) != 0 {
		t.Errorf("cut during speech with short gaps at ticks %v", cuts)
	}
}

func TestChunkerCutsContinuousSpeechAtMax(t *testing.T) {
	cuts := runChunker(repeat(0.1, 100)) // 10 s of unbroken speech
	if len(cuts) != 1 || cuts[0] != 79 { // 8 s = 80 ticks
		t.Errorf("cuts = %v, want one cut at tick 79", cuts)
	}
}

func TestChunkerCutsSilenceOnlyAtMax(t *testing.T) {
	cuts := runChunker(repeat(0.002, 100))
	if len(cuts) != 1 || cuts[0] != 79 {
		t.Errorf("cuts = %v, want one cut at tick 79 (no early cut without speech)", cuts)
	}
}

// TestChunkerLearnsSteadyNoise checks background noise above speechMinLevel
// (a fan, a busy room) is learned as noise, so pauses are still detected.
func TestChunkerLearnsSteadyNoise(t *testing.T) {
	noise := 0.02
	// 1 s of noise, 1 s of speech (ticks 10–19), then noise again.
	cuts := runChunker(concat(repeat(noise, 10), repeat(0.2, 10), repeat(noise, 20)))
	if len(cuts) == 0 || cuts[0] != 25 {
		t.Errorf("cuts = %v, want first cut at tick 25, 600 ms after speech", cuts)
	}
}

// TestChunkerSpeechFromFirstReading covers talking before the floor has seen
// any quiet: the first dip must still let later speech and pauses register.
func TestChunkerSpeechFromFirstReading(t *testing.T) {
	cuts := runChunker(concat(repeat(0.1, 10), repeat(0.002, 1), repeat(0.1, 10), repeat(0.002, 20)))
	// Last speech at tick 20; cut at 26.
	if len(cuts) == 0 || cuts[0] != 26 {
		t.Errorf("cuts = %v, want first cut at tick 26", cuts)
	}
}
