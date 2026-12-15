package tui

import "time"

// Transcript mode cuts the audio into chunks at pauses in speech, so text
// appears shortly after the speaker stops instead of on a fixed timer.
const (
	// chunkPause is how long the level must stay below the speech threshold,
	// after some speech, before the chunk is cut.
	chunkPause = 600 * time.Millisecond
	// chunkMax caps a chunk's length when nobody pauses (or nobody speaks).
	chunkMax = 8 * time.Second
	// speechMinLevel is the lowest RMS level (0–1) that counts as speech,
	// whatever the noise floor.
	speechMinLevel = 0.01
	// speechOverFloor is how far above the noise floor speech must be.
	speechOverFloor = 3.0
	// floorRise is how quickly the noise floor follows a rising level that is
	// not speech, per observation. It drops at once to any quieter level.
	floorRise = 0.05
)

// pauseChunker decides when to cut a transcript chunk from a stream of
// audio level readings.
type pauseChunker struct {
	start      time.Time // when the current chunk began
	lastSpeech time.Time // last speech in the current chunk; zero if none
	floor      float64   // estimated background noise level
	floorSet   bool      // floor has been seeded from a first reading
}

func (c *pauseChunker) reset(now time.Time) {
	c.start = now
	c.lastSpeech = time.Time{}
}

// observe records the audio level at now and reports whether the chunk
// should be cut there: after speech followed by chunkPause of quiet, or once
// the chunk reaches chunkMax. A cut starts the next chunk at now.
func (c *pauseChunker) observe(now time.Time, level float64) bool {
	if !c.floorSet {
		// Seed from the first reading, so steady background noise above
		// speechMinLevel is learned as noise rather than taken for speech.
		// If that reading was speech, the next quieter one lowers the floor.
		c.floor, c.floorSet = level, true
	}
	speech := level > max(speechMinLevel, c.floor*speechOverFloor)
	switch {
	case level < c.floor:
		c.floor = level
	case !speech:
		// Speech never raises the floor, or loud talk would hide later speech.
		c.floor += (level - c.floor) * floorRise
	}
	if speech {
		c.lastSpeech = now
	}

	paused := !c.lastSpeech.IsZero() && now.Sub(c.lastSpeech) >= chunkPause
	if paused || now.Sub(c.start) >= chunkMax {
		c.reset(now)
		return true
	}
	return false
}
