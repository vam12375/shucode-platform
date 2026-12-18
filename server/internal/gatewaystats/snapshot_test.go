package gatewaystats

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAtomicSnapshot(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "sample.json")
	now := time.Now().UTC()
	for i := 1; i <= 2; i++ {
		egress := float64(i)
		s := Snapshot{SampledAt: now, Active: i, Limit: 100, Streams: i, EgressMbps: &egress}
		if err := Write(file, s); err != nil {
			t.Fatal(err)
		}
		stat, err := os.Stat(file)
		if err != nil || stat.Mode().Perm() & ^os.FileMode(0644) != 0 {
			t.Fatal("unsafe permissions or missing file")
		}
		got, err := Read(file)
		if err != nil || got.Active != i || got.EgressMbps == nil || *got.EgressMbps != egress || !got.SampledAt.Equal(now) {
			t.Fatalf("%v: %+v", err, got)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("temporary file left behind")
	}
	if err := Write(file, Snapshot{SampledAt: now, Limit: 1, Interrupted: 2, Streams: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(file); err == nil {
		t.Fatal("impossible interrupted count")
	}
	if err := os.WriteFile(file, make([]byte, 17<<10), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(file); err == nil {
		t.Fatal("oversized file")
	}
}
