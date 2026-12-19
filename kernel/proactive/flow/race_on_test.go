//go:build race

package flow

// raceEnabled is true under the race detector, which slows everything several times: the scale benchmark skips.
const raceEnabled = true
