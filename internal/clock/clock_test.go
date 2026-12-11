package clock

import (
	"testing"
	"time"
)

func TestFakeClockOrderingAndTimers(t *testing.T) {
	start := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	fc := NewFake(start)

	t1 := fc.NewTimer(10 * time.Millisecond)
	t2 := fc.NewTimer(10 * time.Millisecond)
	t3 := fc.NewTimer(5 * time.Millisecond)

	if !t1.Stop() {
		t.Fatal("expected t1.Stop() to return true")
	}
	if t1.Stop() {
		t.Fatal("expected second t1.Stop() to return false")
	}

	fc.Advance(6 * time.Millisecond)
	select {
	case got := <-t3.C():
		if !got.Equal(start.Add(5 * time.Millisecond)) {
			t.Fatalf("t3 fired at %v, want %v", got, start.Add(5*time.Millisecond))
		}
	default:
		t.Fatal("expected t3 to fire")
	}

	select {
	case <-t2.C():
		t.Fatal("t2 should not fire at 6ms")
	default:
	}

	t1.Reset(2 * time.Millisecond)
	fc.Advance(4 * time.Millisecond)

	select {
	case got := <-t1.C():
		if !got.Equal(start.Add(8 * time.Millisecond)) {
			t.Fatalf("t1 fired at %v, want %v", got, start.Add(8*time.Millisecond))
		}
	default:
		t.Fatal("expected t1 to fire after reset")
	}

	select {
	case got := <-t2.C():
		if !got.Equal(start.Add(10 * time.Millisecond)) {
			t.Fatalf("t2 fired at %v, want %v", got, start.Add(10*time.Millisecond))
		}
	default:
		t.Fatal("expected t2 to fire at 10ms")
	}
}

func TestFakeTicker(t *testing.T) {
	start := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	fc := NewFake(start)

	tk := fc.NewTicker(100 * time.Millisecond)
	defer tk.Stop()

	fc.Advance(350 * time.Millisecond)

	var ticks int
	for len(tk.C()) > 0 {
		<-tk.C()
		ticks++
	}
	// Channel capacity is 1, so only the latest missed tick is buffered if unconsumed.
	if ticks != 1 {
		t.Fatalf("expected 1 buffered tick, got %d", ticks)
	}

	fc.Advance(50 * time.Millisecond)
	select {
	case got := <-tk.C():
		if !got.Equal(start.Add(400 * time.Millisecond)) {
			t.Fatalf("tick at %v, want %v", got, start.Add(400*time.Millisecond))
		}
	default:
		t.Fatal("expected tick at 400ms")
	}

	tk.Reset(50 * time.Millisecond)
	fc.Advance(50 * time.Millisecond)
	select {
	case <-tk.C():
	default:
		t.Fatal("expected tick 50ms after reset")
	}
}
