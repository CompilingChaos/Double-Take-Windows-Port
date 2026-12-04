package netdns

import "testing"

func TestUsesCloudflareLooksAtTheFirstIPv4Resolver(t *testing.T) {
	cases := []struct {
		servers []string
		want    bool
	}{
		{[]string{"1.1.1.1", "1.0.0.1"}, true},
		{[]string{"2606:4700:4700::1111", "1.0.0.1"}, true},
		{[]string{"192.168.1.1", "1.1.1.1"}, false},
		{[]string{"fe80::1", "192.168.1.1"}, false},
		{nil, false},
	}
	for _, c := range cases {
		if got := usesCloudflare(c.servers); got != c.want {
			t.Errorf("usesCloudflare(%v) = %v, want %v", c.servers, got, c.want)
		}
	}
}

func TestStateCountsOnlyDoubleTakesOwnChange(t *testing.T) {
	on := adapter{Index: 1, Current: []string{"1.1.1.1", "1.0.0.1"}}
	off := adapter{Index: 2, Current: []string{"192.168.1.1"}}
	cases := []struct {
		name     string
		adapters []adapter
		changed  bool
		want     State
		wantErr  error
	}{
		{"switched, every adapter on Cloudflare", []adapter{on}, true, StateOn, nil},
		{"switched, a new adapter is not", []adapter{on, off}, true, StatePartial, nil},
		{"switched, changed back in Settings", []adapter{off}, true, StatePartial, nil},
		{"switched, offline", nil, true, StateOn, nil},
		{"router hands out 1.1.1.1", []adapter{on}, false, StateOff, nil},
		{"not switched", []adapter{off}, false, StateOff, nil},
		{"not switched, offline", nil, false, StateUnavailable, ErrNoAdapter},
	}
	for _, c := range cases {
		state, err := stateOf(c.adapters, c.changed)
		if state != c.want || err != c.wantErr {
			t.Errorf("%s: %v %v, want %v %v", c.name, state, err, c.want, c.wantErr)
		}
	}
	if !StateOn.Changed() || !StatePartial.Changed() || StateOff.Changed() || StateUnavailable.Changed() {
		t.Error("Changed must be true exactly for StateOn and StatePartial")
	}
}
