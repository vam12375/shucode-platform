// Package gatewaystats shares only the current single-instance gateway measurements.
package gatewaystats

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

type Snapshot struct {
	SampledAt    time.Time `json:"sampledAt"`
	Active       int       `json:"active"`
	Limit        int       `json:"limit"`
	Queued       int       `json:"queued"`
	QueueLimit   int       `json:"queueLimit"`
	WaitSeconds  int       `json:"waitSeconds"`
	Rejected     uint64    `json:"rejected"`
	TimedOut     uint64    `json:"timedOut"`
	EgressMbps   *float64  `json:"egressMbps"`
	CapacityMbps float64   `json:"capacityMbps"`
	PauseMbps    float64   `json:"pauseMbps"`
	ResumeMbps   float64   `json:"resumeMbps"`
	Paused       bool      `json:"paused"`
	TTFTP95Ms    int64     `json:"ttftP95Ms"`
	TTFTSamples  int       `json:"ttftSamples"`
	Streams      int       `json:"streams"`
	Stalled      int       `json:"stalled"`
	Interrupted  int       `json:"interrupted"`
}

// Write publishes one complete file. A simultaneous reader sees either the old or the new sample.
func Write(path string, s Snapshot) error {
	payload, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".gateway-stats-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(payload); err == nil {
		err = f.Chmod(0644)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

var errInvalid = errors.New("invalid gateway measurements")

// Read never exposes arbitrary JSON fields or unbounded file contents to the console.
func Read(path string) (Snapshot, error) {
	const maxSize = 16 << 10
	f, err := os.Open(path)
	if err != nil {
		return Snapshot{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return Snapshot{}, err
	}
	var s Snapshot
	if len(data) > maxSize || json.Unmarshal(data, &s) != nil || s.SampledAt.IsZero() ||
		s.Active < 0 || s.Limit <= 0 || s.Queued < 0 || s.QueueLimit < 0 || s.WaitSeconds < 0 ||
		s.EgressMbps != nil && *s.EgressMbps < 0 || s.CapacityMbps < 0 || s.PauseMbps < 0 || s.ResumeMbps < 0 ||
		s.TTFTP95Ms < 0 || s.TTFTSamples < 0 || s.Streams < 0 ||
		s.Stalled < 0 || s.Stalled > s.Streams || s.Interrupted < 0 || s.Interrupted > s.Streams {
		return Snapshot{}, errInvalid
	}
	return s, nil
}
