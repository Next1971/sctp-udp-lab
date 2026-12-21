// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package sctp

import (
	"sync/atomic"
	"testing"
	"time"
)

// newBbrTestAssoc returns an Association with just enough state for the
// BBR unit tests (MTU + cwnd + rwnd + srtt).
func newBbrTestAssoc(mtu uint32) *Association {
	a := &Association{}
	atomic.StoreUint32(&a.mtu, mtu)
	a.setCWND(4380)
	a.setRWND(4 << 20)
	a.srtt.Store(float64(0)) // SRTT() would panic on a nil atomic.Value
	a.bbrEnabled = true
	a.paceEnabled = true // production init sets this for SCTP_BBR=1
	a.bbrPacingGain = bbrStartupPacingGain

	return a
}

// TestBBRStartupPlateau verifies the STARTUP exit condition: growth below
// 25% across the three most recent rate samples.
func TestBBRStartupPlateau(t *testing.T) {
	a := newBbrTestAssoc(1200)

	// Not enough samples yet.
	if a.bbrStartupPlateau() {
		t.Fatal("plateau reported with fewer than 3 samples")
	}

	// Rising samples: 1000 -> 2000 -> 3000 (>25% growth each).
	a.bbrRecordRate(1000)
	a.bbrRecordRate(2000)
	a.bbrRecordRate(3000)
	if a.bbrStartupPlateau() {
		t.Fatal("plateau reported on rising samples")
	}

	// Flat samples: 3100 -> 3150 -> 3180 (<=25% total).
	a.bbrRecordRate(3100)
	a.bbrRecordRate(3150)
	a.bbrRecordRate(3180)
	if !a.bbrStartupPlateau() {
		t.Fatal("plateau not reported on flat samples")
	}
}

// TestBBRStateTransitions walks STARTUP -> DRAIN -> PROBE_BW and checks
// the pacing gains along the way, including the probe-gain cycle.
func TestBBRStateTransitions(t *testing.T) {
	a := newBbrTestAssoc(1200)
	a.bbrState = bbrStateStartup

	// Growing rates: STARTUP must not exit.
	for i := 0; i < 6; i++ {
		a.bbrRecordRate(1000 + float64(i)*2000)
	}
	a.bbrAdvanceState()
	if a.bbrState != bbrStateStartup {
		t.Fatalf("left STARTUP on growing rates (state=%d)", a.bbrState)
	}

	// Flat rates: STARTUP -> DRAIN with the drain gain.
	for i := 0; i < 3; i++ {
		a.bbrRecordRate(12000 + float64(i))
	}
	a.bbrAdvanceState()
	if a.bbrState != bbrStateDrain {
		t.Fatalf("expected DRAIN, got state=%d", a.bbrState)
	}
	if a.bbrPacingGain != bbrDrainPacingGain {
		t.Fatalf("drain pacing gain = %f, want %f", a.bbrPacingGain, bbrDrainPacingGain)
	}

	// Two drain rounds: DRAIN -> PROBE_BW with the first probe gain (1.25).
	a.bbrAdvanceState()
	a.bbrAdvanceState()
	if a.bbrState != bbrStateProbeBW {
		t.Fatalf("expected PROBE_BW, got state=%d", a.bbrState)
	}
	if a.bbrPacingGain != 1.25 {
		t.Fatalf("first probe gain = %f, want 1.25", a.bbrPacingGain)
	}

	// The gain cycle continues 0.75, 1, 1, ... and wraps at 8 rounds.
	wantCycle := []float64{0.75, 1, 1, 1, 1, 1, 1, 1.25}
	for _, want := range wantCycle {
		a.bbrAdvanceState()
		if a.bbrPacingGain != want {
			t.Fatalf("probe gain = %f, want %f", a.bbrPacingGain, want)
		}
	}
}

// TestBBRStartupHardCap checks the round-count failsafe.
func TestBBRStartupHardCap(t *testing.T) {
	a := newBbrTestAssoc(1200)
	a.bbrState = bbrStateStartup
	a.bbrRounds = bbrStartupExitRounds - 1
	a.bbrAdvanceState()
	if a.bbrState != bbrStateDrain {
		t.Fatalf("hard cap did not exit STARTUP (state=%d)", a.bbrState)
	}
}

// TestBBRCwndTarget verifies cwnd = max(4xMTU, cwndGain x bw x minRTT),
// the receive-window cap and the 4xMTU floor.
func TestBBRCwndTarget(t *testing.T) {
	a := newBbrTestAssoc(1200)
	a.bbrRecordRate(10_000_000) // 10 MB/s
	for i := 0; i < bbrSrttLen; i++ {
		a.bbrSrttRing[i] = 40.0 // minRTT proxy 40 ms
	}
	a.bbrApplyWindow()
	want := uint32(10_000_000 * 0.040 * bbrCwndGain)
	if want%1 != 0 { //nolint:staticcheck
		want++
	}
	if got := a.CWND(); got != want {
		t.Fatalf("cwnd = %d, want %d (2xBDP at 10MB/s x 40ms)", got, want)
	}

	// The receive window caps a runaway estimate.
	a.bbrRecordRate(1_000_000_000) // 1 GB/s
	a.bbrApplyWindow()
	if got := a.CWND(); uint64(got) > 4<<20 {
		t.Fatalf("cwnd %d exceeds rwnd 4MB", got)
	}

	// A tiny estimate falls back to the 4xMTU floor.
	a.bbrBwRing = [bbrBwLen]float64{}
	a.bbrRecordRate(1)
	a.bbrApplyWindow()
	if got := a.CWND(); got < 4*1200 {
		t.Fatalf("cwnd %d below 4xMTU floor", got)
	}
}

// TestBBRPacingRateFromBw verifies the pacing rate override: bw x gain.
func TestBBRPacingRateFromBw(t *testing.T) {
	a := newBbrTestAssoc(1200)
	a.bbrRecordRate(2_000_000) // 2 MB/s
	a.bbrPacingGain = 1.25
	if got := a.paceRateLocked(); got != 2_000_000*1.25 {
		t.Fatalf("pacing rate = %f, want %f", got, 2_000_000*1.25)
	}

	// Before the first sample: fall back to cwnd/SRTT (never negative).
	b := newBbrTestAssoc(1200)
	if got := b.paceRateLocked(); got < 0 {
		t.Fatalf("pacing rate negative before first sample: %f", got)
	}
}

// TestBBRStartupUnpaced verifies that STARTUP bypasses the token bucket
// (breaks the pacer-timer fixed point); PROBE_BW must respect it.
func TestBBRStartupUnpaced(t *testing.T) {
	a := newBbrTestAssoc(1200)
	a.bbrState = bbrStateStartup
	if !a.paceTakeLocked(65536) {
		t.Fatal("STARTUP must bypass the pacing bucket")
	}
	a.bbrState = bbrStateProbeBW
	// Give the pacer a real rate to work with (bw sample + srtt ring),
	// otherwise the bucket is bypassed as "no rate estimate yet".
	a.bbrRecordRate(1_000_000)
	for i := 0; i < bbrSrttLen; i++ {
		a.bbrSrttRing[i] = 20.0
	}
	a.srtt.Store(20.0)
	a.paceTokens = 0
	a.paceLast = time.Now()
	if a.paceTakeLocked(1200) {
		t.Fatal("PROBE_BW must respect the pacing bucket")
	}
}
