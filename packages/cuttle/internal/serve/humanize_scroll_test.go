package serve

import (
	"math"
	"testing"
	"time"
)

// Every event must be exactly one notch on one axis: CDP reports one wheel tick
// (wheelDeltaY 120) per event whatever its delta, so anything else makes a
// page's wheelDeltaY and deltaY disagree.
func TestPlanScrollWholeNotches(t *testing.T) {
	deltas := []struct {
		dx, dy float64
		nx, ny int
	}{
		{0, 600, 0, 6}, {0, -450, 0, 5}, {120, 800, 1, 8}, {0, 20, 0, 1}, {-300, 0, 3, 0}, {0, 0, 0, 0},
	}
	for seed := range uint64(50) {
		for _, d := range deltas {
			var nx, ny int
			for _, e := range planScroll(newTestRNG(seed), d.dx, d.dy, wheelNotchWindowsPx) {
				switch {
				case e.dx == 0 && e.dy == math.Copysign(wheelNotchWindowsPx, d.dy):
					ny++
				case e.dy == 0 && e.dx == math.Copysign(wheelNotchWindowsPx, d.dx):
					nx++
				default:
					t.Fatalf("seed %d delta (%.0f,%.0f): event (%v,%v) is not one notch on one axis", seed, d.dx, d.dy, e.dx, e.dy)
				}
				if e.dt <= 0 {
					t.Fatalf("seed %d: non-positive dt", seed)
				}
			}
			if nx != d.nx || ny != d.ny {
				t.Fatalf("seed %d delta (%.0f,%.0f): %d x %d notches, want %d x %d", seed, d.dx, d.dy, nx, ny, d.nx, d.ny)
			}
		}
	}
}

func TestPlanScrollCapsNotches(t *testing.T) {
	if n := len(planScroll(newTestRNG(1), 0, 1e6, wheelNotchMacPx)); n != scrollMaxNotches {
		t.Fatalf("a huge scroll produced %d notches, want the cap %d", n, scrollMaxNotches)
	}
}

// The driver's ack waits for the last notch, so even the capped plan - which
// runs 5-7s at natural pace - fits scrollBudget, every notch still paced.
func TestPlanScrollFitsBudget(t *testing.T) {
	for seed := range uint64(20) {
		var total time.Duration
		for _, e := range planScroll(newTestRNG(seed), 0, 1e6, wheelNotchMacPx) {
			if e.dt <= 0 {
				t.Fatalf("seed %d: non-positive dt", seed)
			}
			total += e.dt
		}
		if total > scrollBudget || total < scrollBudget*9/10 {
			t.Fatalf("seed %d: 100 notches paced over %v, want just under the %v budget", seed, total, scrollBudget)
		}
	}
}

// A long scroll is rolled in strokes: quick notches inside one, and a finger
// repositioning pause between them, never one flat cadence.
func TestPlanScrollStrokes(t *testing.T) {
	for seed := range uint64(20) {
		evs := planScroll(newTestRNG(seed), 0, 2000, wheelNotchWindowsPx)
		var quick, pauses int
		var total time.Duration
		for _, e := range evs[1:] {
			total += e.dt
			switch {
			case e.dt < 90*time.Millisecond:
				quick++
			case e.dt > 90*time.Millisecond:
				pauses++
			}
		}
		if quick < len(evs)/2 || pauses < 2 {
			t.Fatalf("seed %d: %d quick gaps and %d pauses over %d notches, want mostly quick with a few pauses", seed, quick, pauses, len(evs))
		}
		if total > 5*time.Second {
			t.Fatalf("seed %d: 20 notches took %v", seed, total)
		}
	}
}

func TestScrollEnvelopeBounds(t *testing.T) {
	for i := range 101 {
		p := float64(i) / 100
		if v := scrollEnvelope(p); v < 0.4-1e-9 || v > 1+1e-9 {
			t.Fatalf("envelope(%.2f)=%.3f outside [0.4,1]", p, v)
		}
	}
}

func TestPlanScrollDeterministic(t *testing.T) {
	a := planScroll(newTestRNG(9), 40, 700, wheelNotchWindowsPx)
	b := planScroll(newTestRNG(9), 40, 700, wheelNotchWindowsPx)
	if len(a) != len(b) {
		t.Fatalf("nondeterministic length: %d vs %d", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("notch %d differs: %+v vs %+v", i, a[i], b[i])
		}
	}
}
