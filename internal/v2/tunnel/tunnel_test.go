package tunnel

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

type stubSession struct {
	info      TunnelInfo
	dialFn    func(ctx context.Context, network, address string) (net.Conn, error)
	closed    bool
	closeHook func()
}

func (s *stubSession) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if s.dialFn != nil {
		return s.dialFn(ctx, network, address)
	}
	return nil, errors.New("dial not implemented")
}

func (s *stubSession) ListenPacket(network, address string) (net.PacketConn, error) {
	return nil, errors.New("udp not implemented")
}

func (s *stubSession) Info() TunnelInfo { return s.info }
func (s *stubSession) Close() error {
	s.closed = true
	if s.closeHook != nil {
		s.closeHook()
	}
	return nil
}

func TestExtractOVPNRemoteAndSoftEtherPorts(t *testing.T) {
	ovpn := `
client
dev tun
proto tcp
remote 126.34.160.86 1376
cipher AES-128-CBC
`
	proto, port := ExtractOVPNRemote(ovpn)
	if proto != "tcp" || port != 1376 {
		t.Fatalf("expected tcp/1376, got %s/%d", proto, port)
	}
	ports := SoftEtherCandidatePorts(CandidateNode{
		IP:         "126.34.160.86",
		OVPNConfig: ovpn,
	})
	if len(ports) == 0 || ports[0] != 1376 {
		t.Fatalf("expected OVPN TCP port 1376 first, got %v", ports)
	}
	// UDP OVPN port should come after standard SoftEther TCP ports.
	udpPorts := SoftEtherCandidatePorts(CandidateNode{
		IP:        "1.2.3.4",
		OVPNProto: "udp",
		OVPNPort:  1195,
	})
	if udpPorts[0] != 443 || udpPorts[len(udpPorts)-1] != 1195 {
		t.Fatalf("unexpected port ordering for udp ovpn: %v", udpPorts)
	}
}

func TestGovpnProviderSoftEtherFirstWithOpenVPNFallback(t *testing.T) {
	var seCalled, ovpnCalled bool
	provider := NewGovpnProvider(GovpnOptions{
		PreferSoftEther: true,
		AllowOpenVPN:    true,
		dialSoftEtherFn: func(ctx context.Context, node CandidateNode) (Session, error) {
			seCalled = true
			return nil, errors.New("no open softether port")
		},
		dialOpenVPNFn: func(ctx context.Context, node CandidateNode) (Session, error) {
			ovpnCalled = true
			return &stubSession{
				info: TunnelInfo{
					NodeID:   node.ID,
					IP:       node.IP,
					Protocol: ProtocolOpenVPN,
				},
			}, nil
		},
	})

	sess, err := provider.Dial(context.Background(), CandidateNode{
		ID:         "n1",
		IP:         "198.51.100.10",
		OVPNConfig: "client\nremote 198.51.100.10 1194\n",
	})
	if err != nil {
		t.Fatalf("expected fallback to openvpn to succeed, got %v", err)
	}
	if !seCalled || !ovpnCalled {
		t.Fatalf("expected both softether and openvpn to be tried, got se=%v ovpn=%v", seCalled, ovpnCalled)
	}
	if sess.Info().Protocol != ProtocolOpenVPN {
		t.Fatalf("expected openvpn session, got %s", sess.Info().Protocol)
	}
}

func TestVerifyExitFailClosedThroughTunnel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cdn-cgi/trace" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("fl=123\nip=203.0.113.77\nloc=JP\n"))
	}))
	defer srv.Close()

	srvAddr := strings.TrimPrefix(srv.URL, "http://")
	sess := &stubSession{
		dialFn: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != "1.1.1.1:80" {
				return nil, errors.New("unexpected probe target: " + address)
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", srvAddr)
		},
	}

	provider := NewGovpnProvider(GovpnOptions{
		ProbeTimeout: 3 * time.Second,
		traceURL:     "http://1.1.1.1/cdn-cgi/trace",
	})
	res, err := provider.VerifyExit(context.Background(), sess)
	if err != nil {
		t.Fatalf("VerifyExit failed: %v", err)
	}
	if res.ExitIP != "203.0.113.77" {
		t.Fatalf("expected exit IP 203.0.113.77, got %q", res.ExitIP)
	}
	if res.TTFB < 0 {
		t.Fatalf("expected non-negative TTFB, got %v", res.TTFB)
	}
}

func TestConcurrencyLimiterAndMemoryGuard(t *testing.T) {
	lim := NewConcurrencyLimiter(2, 1, 2)
	rel1, err := lim.AcquireDial(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	rel2, err := lim.AcquireDial(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := lim.AcquireDial(ctx, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected semaphore block timeout, got %v", err)
	}
	rel1()
	rel2()

	// High traffic should throttle low-priority dials.
	f1 := lim.TrackFlow()
	f2 := lim.TrackFlow()
	if _, err := lim.AcquireDial(context.Background(), true); !errors.Is(err, ErrHighTrafficThrottled) {
		t.Fatalf("expected ErrHighTrafficThrottled, got %v", err)
	}
	f1()
	f2()

	guard := &MemoryGuard{
		MinAvailableMiB: 96,
		readMemInfo:     func() (int64, bool) { return 64, true },
	}
	if err := guard.AllowLowPriority(); !errors.Is(err, ErrMemoryPressure) {
		t.Fatalf("expected ErrMemoryPressure, got %v", err)
	}
}

func TestSpeedtestRotatesPastHTTP403ChallengeToHealthyMirror(t *testing.T) {
	payload := make([]byte, 128*1024)
	for i := range payload {
		payload[i] = 'A'
	}
	var hitBlocked, hitHealthy, hitUpload int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cdn-cgi/trace":
			_, _ = w.Write([]byte("ip=203.0.113.88\n"))
		case "/blocked":
			hitBlocked++
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("challenge"))
		case "/healthy":
			hitHealthy++
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload)
		case "/slurp":
			hitUpload++
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	srvHost, srvPort, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	sess := &stubSession{
		dialFn: func(ctx context.Context, network, address string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", net.JoinHostPort(srvHost, srvPort))
		},
	}

	provider := NewGovpnProvider(GovpnOptions{
		ProbeTimeout:     3 * time.Second,
		SpeedtestTimeout: 5 * time.Second,
		traceURL:         "http://" + srvHost + ":" + srvPort + "/cdn-cgi/trace",
		downloadEndpoints: []speedtestEndpoint{
			{Name: "blocked-403", Host: srvHost, Path: "/blocked", Scheme: "http", Port: srvPort},
			{Name: "healthy-206", Host: srvHost, Path: "/healthy", UseRange: true, Scheme: "http", Port: srvPort},
		},
		uploadEndpoints: []speedtestEndpoint{
			{Name: "blocked-up", Host: srvHost, Path: "/blocked", Scheme: "http", Port: srvPort},
			{Name: "healthy-up", Host: srvHost, Path: "/slurp", Scheme: "http", Port: srvPort},
		},
	})

	res, err := provider.Speedtest(context.Background(), sess, len(payload))
	if err != nil {
		t.Fatalf("expected fallback speedtest to succeed, got %v", err)
	}
	if hitBlocked < 2 || hitHealthy != 1 || hitUpload != 1 {
		t.Fatalf("unexpected hit counts: blocked=%d healthy=%d upload=%d", hitBlocked, hitHealthy, hitUpload)
	}
	if res.ExitIP != "203.0.113.88" || res.BytesRead != int64(len(payload)) || res.DownloadMbps <= 0 || res.UploadMbps <= 0 {
		t.Fatalf("unexpected speedtest result: %+v", res)
	}
}

func TestWireMeterCountsUpstreamRXAndTXBytes(t *testing.T) {
	// Echo upstream server that sends a 4096-byte burst after receiving client bytes.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	upstreamReply := make([]byte, 4096)
	for i := range upstreamReply {
		upstreamReply[i] = byte(i % 251)
	}
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 128)
		_, _ = conn.Read(buf)
		_, _ = conn.Write(upstreamReply)
	}()

	meter, localPort, err := startWireMeter(ln.Addr().String(), 3*time.Second)
	if err != nil {
		t.Fatalf("startWireMeter failed: %v", err)
	}
	defer meter.Close()

	cli, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort)), 3*time.Second)
	if err != nil {
		t.Fatalf("dial meter failed: %v", err)
	}
	defer cli.Close()

	clientReq := []byte("hello-softether-meter")
	if _, err := cli.Write(clientReq); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(upstreamReply))
	if _, err := io.ReadFull(cli, got); err != nil {
		t.Fatal(err)
	}
	wantRX := int64(len(upstreamReply))
	wantTX := int64(len(clientReq))
	deadline := time.Now().Add(2 * time.Second)
	var rx, tx int64
	for {
		rx, tx = meter.WireStats()
		if rx == wantRX && tx == wantTX {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected wireMeter rx=%d tx=%d, got rx=%d tx=%d", wantRX, wantTX, rx, tx)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestDialOrderPreferOpenVPNForBidirectionalBilling(t *testing.T) {
	var order []string
	ovpnErr := error(nil)
	p := NewGovpnProvider(GovpnOptions{
		PreferSoftEther: true,
		PreferOpenVPN:   true,
		AllowOpenVPN:    true,
		dialSoftEtherFn: func(ctx context.Context, node CandidateNode) (Session, error) {
			order = append(order, "softether")
			return &stubSession{info: TunnelInfo{Protocol: ProtocolSoftEther}}, nil
		},
		dialOpenVPNFn: func(ctx context.Context, node CandidateNode) (Session, error) {
			order = append(order, "openvpn")
			if ovpnErr != nil {
				return nil, ovpnErr
			}
			return &stubSession{info: TunnelInfo{Protocol: ProtocolOpenVPN}}, nil
		},
	})

	node := CandidateNode{ID: "n1", IP: "203.0.113.10", OVPNConfig: "remote 203.0.113.10 1194"}
	sess, err := p.Dial(context.Background(), node)
	if err != nil || sess.Info().Protocol != ProtocolOpenVPN {
		t.Fatalf("expected openvpn first when PreferOpenVPN=true, got sess=%v err=%v", sess, err)
	}

	// OpenVPN failure must fall back to SoftEther cleanly.
	order = nil
	ovpnErr = errors.New("ovpn auth rejected")
	sess, err = p.Dial(context.Background(), node)
	if err != nil || sess.Info().Protocol != ProtocolSoftEther {
		t.Fatalf("expected softether fallback when openvpn fails, got sess=%v err=%v", sess, err)
	}
	if len(order) != 2 || order[0] != "openvpn" || order[1] != "softether" {
		t.Fatalf("unexpected dial order: %v", order)
	}

	// Switching PreferOpenVPN off restores SoftEther-first order immediately.
	order = nil
	ovpnErr = nil
	p.SetPreferOpenVPN(false)
	sess, err = p.Dial(context.Background(), node)
	if err != nil || sess.Info().Protocol != ProtocolSoftEther {
		t.Fatalf("expected softether first after SetPreferOpenVPN(false), got sess=%v err=%v", sess, err)
	}
}
