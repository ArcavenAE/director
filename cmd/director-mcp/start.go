package main

import (
	"time"
)

// DIRECTOR_START (I-634, DS2): an explicit start for a durable the seat creates.

type startMode int

const (
	startInherit startMode = iota
	startHead
	startAfter
	startSince
	startAll
)

type startSpec struct {
	mode  startMode
	seq   uint64
	since time.Time
	raw   string
}

// parseStart is the red stub: every value reads as inherit.
func parseStart(raw string) (startSpec, error) { return startSpec{}, nil }

// startFromEnv is the red stub: DIRECTOR_START is not read yet.
func startFromEnv() startSpec { return startSpec{} }
