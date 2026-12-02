package airplay

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

// Port of omarroth/doubletake 5589694: a volume change must neither hold the
// shared control connection for the default 30 s nor continue on a connection
// whose reply stream is out of step.
func TestSetAudioVolumeDistinguishesRefusalFromBrokenControl(t *testing.T) {
	for _, tc := range []struct {
		name          string
		response      string // empty: never answer
		wantErr       bool
		wantStreamErr bool
	}{
		{name: "accepted", response: "RTSP/1.0 200 OK\r\nContent-Length: 0\r\n\r\n"},
		{name: "unsupported", response: "RTSP/1.0 501 Not Implemented\r\nContent-Length: 0\r\n\r\n", wantErr: true},
		{name: "partial", response: "RTSP/1.0 200 OK\r\nContent-Length: 100\r\n\r\nvolume: -18\r\n", wantErr: true, wantStreamErr: true},
		{name: "unanswered", wantErr: true, wantStreamErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clientConn, serverConn := net.Pipe()
			defer clientConn.Close()
			session := &MirrorSession{
				client:     &AirPlayClient{conn: clientConn},
				sessionURI: "rtsp://example/session",
				streamDone: make(chan struct{}),
			}
			serverErr := make(chan error, 1)
			go func() {
				defer serverConn.Close()
				req, err := readRTSPTestRequest(bufio.NewReader(serverConn))
				if err == nil && (req.method != "SET_PARAMETER" || string(req.body) != "volume: -144.000000\r\n") {
					err = fmt.Errorf("unexpected volume request: %+v", req)
				}
				if err == nil && tc.response != "" {
					_, err = io.WriteString(serverConn, tc.response)
				}
				if err == nil && tc.response == "" {
					// Hold the connection open without replying until the client
					// gives up and closes it.
					_, _ = io.Copy(io.Discard, serverConn)
				}
				serverErr <- err
			}()

			started := time.Now()
			err := session.SetAudioMuted(true)
			if elapsed := time.Since(started); elapsed > receiverVolumeRequestTimeout+2*time.Second {
				t.Fatalf("volume request took %v, want at most about %v", elapsed, receiverVolumeRequestTimeout)
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("SetAudioMuted error = %v, want error %t", err, tc.wantErr)
			}
			if streamErr := session.streamFailure(); (streamErr != nil) != tc.wantStreamErr {
				t.Fatalf("stream failure = %v, want failure %t", streamErr, tc.wantStreamErr)
			}
			if err := <-serverErr; err != nil {
				t.Fatal(err)
			}
		})
	}
}
