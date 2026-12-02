package airplay

import (
	"errors"
	"testing"
	"time"
)

// Port of omarroth/doubletake 02f8066: a shared sink queues pictures up to its
// receiver's playout lead, keeps the 250 ms floor, and never exceeds 2 s.
func TestBroadcastSinkWithLongerPlayoutLeadPreservesFrameOrder(t *testing.T) {
	broadcast := NewBroadcastCaptureWithFrameRate(nil, 30)
	sink := broadcast.AddSinkWithPlayoutLead(2 * time.Second)
	defer sink.Close()
	for i := range 45 {
		if err := sink.enqueueFrame(VideoAccessUnit{AnnexB: []byte{byte(i)}}); err != nil {
			t.Fatalf("receiver with longer lead could not queue frame %d: %v", i, err)
		}
	}
	for i := range 45 {
		frame, err := sink.ReadVideoAccessUnit()
		if err != nil || len(frame.AnnexB) != 1 || frame.AnnexB[0] != byte(i) {
			t.Fatalf("read frame %d = %x, %v", i, frame.AnnexB, err)
		}
	}
}

func TestBroadcastSinkPlayoutLeadBudget(t *testing.T) {
	for _, test := range []struct {
		name string
		lead time.Duration
		// Nominal 30 fps frames admitted before the backlog error. A frame is
		// admitted while the queue holds less than the budget; one frame is
		// 33,333,333 ns, so 15 frames are just under 500 ms and 60 just under 2 s.
		accepted int
	}{
		{name: "no lead keeps 250 ms", lead: 0, accepted: 8},
		{name: "short lead keeps 250 ms", lead: 100 * time.Millisecond, accepted: 8},
		{name: "500 ms lead", lead: 500 * time.Millisecond, accepted: 16},
		{name: "lead capped at 2 s", lead: 10 * time.Second, accepted: 61},
	} {
		t.Run(test.name, func(t *testing.T) {
			sink := NewBroadcastCaptureWithFrameRate(nil, 30).AddSinkWithPlayoutLead(test.lead)
			defer sink.Close()
			for i := range test.accepted {
				if err := sink.enqueueFrame(VideoAccessUnit{AnnexB: []byte{1}}); err != nil {
					t.Fatalf("enqueue frame %d: %v", i+1, err)
				}
			}
			if err := sink.enqueueFrame(VideoAccessUnit{AnnexB: []byte{1}}); !errors.Is(err, errBroadcastSinkBacklog) {
				t.Fatalf("enqueue frame %d = %v, want backlog error", test.accepted+1, err)
			}
		})
	}
}
