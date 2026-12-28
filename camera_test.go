package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mochi "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"
)

var clip = sync.OnceValues(func() ([]byte, error) {
	return exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=640x360:rate=10", "-t", "20",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-g", "20", "-bf", "0", "-f", "flv", "-").Output()
})

// fakePrinter speaks the LAN protocol on the real ports of a loopback address.
type fakePrinter struct {
	ip, model, path, ctrlType string
	on                        atomic.Bool
	starts                    atomic.Int32
	conns                     atomic.Int32
	mu                        sync.Mutex
	cut                       chan struct{}
	broker                    *mochi.Server
}

const fakeToken = "0123456789abcdefFEDCBA9876543210"

func startPrinter(t *testing.T, ip, model, path, ctrlType string, on bool) *fakePrinter {
	t.Helper()
	data, err := clip()
	if err != nil {
		t.Fatal(err)
	}
	p := &fakePrinter{ip: ip, model: model, path: path, ctrlType: ctrlType, cut: make(chan struct{})}
	p.on.Store(on)

	m := http.NewServeMux()
	m.HandleFunc("GET /info", func(w http.ResponseWriter, r *http.Request) {
		d := map[string]any{"ctrlType": ctrlType, "token": fakeToken, "ctrlInfoUrl": "http://" + ip + ":18910/ctrl", "modelId": model, "modelName": "Anycubic Test " + model}
		if ctrlType == "old" {
			d = map[string]any{"modelName": "Anycubic Kobra 2 Pro"}
		}
		if model == modelKobraX {
			d["rtspUrl"] = "http://" + ip + ":18088" + path
		}
		json.NewEncoder(w).Encode(d)
	})
	m.HandleFunc("POST /ctrl", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("sign") != md5hex(md5hex(fakeToken[:16])+q.Get("ts")+q.Get("nonce")) || len(q.Get("did")) != 32 {
			fmt.Fprint(w, `{"code":403}`)
			return
		}
		plain, _ := json.Marshal(map[string]string{"broker": "mqtts://" + ip + ":9883", "username": "u", "password": "p", "deviceId": "dev1"})
		n := 16 - len(plain)%16
		plain = append(plain, bytes.Repeat([]byte{byte(n)}, n)...)
		b, _ := aes.NewCipher([]byte(fakeToken[16:]))
		iv := make([]byte, 16)
		copy(iv, "short-iv")
		cipher.NewCBCEncrypter(b, iv).CryptBlocks(plain, plain)
		json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]string{"info": base64.StdEncoding.EncodeToString(plain), "token": "short-iv"}})
	})
	serve(t, ip+":18910", m)

	cam := http.NewServeMux()
	cam.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		if !p.on.Load() {
			http.Error(w, "off", 404)
			return
		}
		p.conns.Add(1)
		p.mu.Lock()
		cut := p.cut
		p.mu.Unlock()
		w.Write(flvHeader)
		start := time.Now()
		for loop := uint32(0); ; loop++ {
			f, _ := newFLVReader(bytes.NewReader(data))
			for {
				tag, err := f.next()
				if err != nil {
					break
				}
				ts := tag.ts + loop*20000
				select {
				case <-cut:
					return
				case <-r.Context().Done():
					return
				case <-time.After(time.Until(start.Add(time.Duration(ts) * time.Millisecond))):
				}
				w.Write(tag.encode(ts))
				w.(http.Flusher).Flush()
			}
		}
	})
	serve(t, ip+":18088", cam)

	if ctrlType == "lan" {
		p.broker = mochi.New(&mochi.Options{InlineClient: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		p.broker.AddHook(new(auth.Hook), &auth.Options{Ledger: &auth.Ledger{Auth: auth.AuthRules{{Username: "u", Password: "p", Allow: true}}}})
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
		der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
		tc := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
		if err := p.broker.AddListener(listeners.NewTCP(listeners.Config{ID: "t", Address: ip + ":9883", TLSConfig: tc})); err != nil {
			t.Fatal(err)
		}
		base := topicPrefix + "web/printer/" + model + "/dev1/"
		p.broker.Subscribe(base+"video", 1, func(_ *mochi.Client, _ packets.Subscription, pk packets.Packet) {
			var c struct{ Type, Action string }
			if json.Unmarshal(pk.Payload, &c) == nil && c.Type == "video" && c.Action == "startCapture" {
				p.starts.Add(1)
				p.on.Store(true)
			}
		})
		p.broker.Subscribe(base+"info", 2, func(*mochi.Client, packets.Subscription, packets.Packet) {
			go p.broker.Publish(topicPrefix+"printer/public/"+model+"/dev1/info/report",
				[]byte(`{"type":"info","data":{"urls":{"rtspUrl":"http://10.9.9.9:18088`+path+`"}}}`), false, 0)
		})
		go p.broker.Serve()
		t.Cleanup(func() { p.broker.Close() })
	}
	return p
}

func (p *fakePrinter) interrupt() {
	p.mu.Lock()
	defer p.mu.Unlock()
	close(p.cut)
	p.cut = make(chan struct{})
}

func serve(t *testing.T, addr string, h http.Handler) {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: h}
	go s.Serve(ln)
	t.Cleanup(func() { s.Close() })
}

func startApp(t *testing.T) (*app, string) {
	t.Helper()
	dir := t.TempDir()
	a := &app{path: filepath.Join(dir, "k.json")}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, a.port, _ = net.SplitHostPort(ln.Addr().String())
	s := &http.Server{Handler: a.handler()}
	go s.Serve(ln)
	t.Cleanup(func() {
		for _, c := range a.cams {
			c.close()
		}
		s.Close()
	})
	return a, "http://127.0.0.1:" + a.port
}

func mustAdd(t *testing.T, a *app, name, ip string) string {
	t.Helper()
	c, err := a.add(cameraConfig{Name: name, IP: ip})
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}

// record plays the relay's address with ffmpeg, the library behind the OBS media source.
func record(t *testing.T, u string, seconds int) (frames int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-f", "flv", "-i", u, "-t", fmt.Sprint(seconds), "-f", "framemd5", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, out)
	}
	last := int64(-1)
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "0,") {
			frames++
			var pts int64
			fmt.Sscan(strings.TrimSpace(strings.Split(l, ",")[2]), &pts)
			if pts < last {
				t.Fatalf("time went back: %d after %d", pts, last)
			}
			last = pts
		} else if strings.Contains(strings.ToLower(l), "error") {
			t.Fatalf("decoder: %s", l)
		}
	}
	return frames
}

func TestS1CameraSwitchedOn(t *testing.T) {
	t.Parallel()
	p := startPrinter(t, "127.0.0.21", "20025", "/flv", "lan", false)
	a, base := startApp(t)
	id := mustAdd(t, a, "Anycubic Kobra S1", p.ip)
	if n := record(t, base+"/cam/"+id+".flv", 4); n < 30 {
		t.Fatalf("only %d frames", n)
	}
	if p.starts.Load() == 0 {
		t.Fatal("startCapture was not sent")
	}
}

func TestKobraXDirectAndShared(t *testing.T) {
	t.Parallel()
	p := startPrinter(t, "127.0.0.22", modelKobraX, "/live/tok123", "lan", true)
	a, base := startApp(t)
	id := mustAdd(t, a, "Anycubic Kobra X", p.ip)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if n := record(t, base+"/cam/"+id+".flv", 4); n < 30 {
				t.Errorf("only %d frames", n)
			}
		})
	}
	wg.Wait()
	if p.conns.Load() != 1 || p.starts.Load() != 0 {
		t.Fatalf("connections %d, start commands %d", p.conns.Load(), p.starts.Load())
	}
}

func TestSurvivesInterruption(t *testing.T) {
	t.Parallel()
	p := startPrinter(t, "127.0.0.23", modelKobraX, "/live/abc", "lan", true)
	a, base := startApp(t)
	id := mustAdd(t, a, "X", p.ip)
	go func() { time.Sleep(4 * time.Second); p.interrupt() }()
	if n := record(t, base+"/cam/"+id+".flv", 12); n < 70 {
		t.Fatalf("only %d frames", n)
	}
	if p.conns.Load() < 2 {
		t.Fatal("did not reconnect")
	}
}

func TestExplainsCloudAndOldPrinters(t *testing.T) {
	t.Parallel()
	for ip, c := range map[string]struct {
		mode string
		want error
	}{"127.0.0.24": {"cloud", errCloud}, "127.0.0.25": {"old", errOld}} {
		p := startPrinter(t, ip, "20025", "/flv", c.mode, false)
		cam := newCamera(cameraConfig{Name: "x", IP: p.ip})
		if _, err := cam.session(context.Background(), 0); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.mode, err)
		}
	}
}

func TestGuardAndSettings(t *testing.T) {
	a, base := startApp(t)
	do := func(method, host, hdr, body string) int {
		r, _ := http.NewRequest(method, base+"/api/cameras", strings.NewReader(body))
		r.Host = host
		if hdr != "" {
			r.Header.Set("X-Kamera", hdr)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	me := "127.0.0.1:" + a.port
	good := `{"name":"Kobra S1","ip":"192.168.1.5"}`
	for i, c := range []struct {
		m, host, hdr, body string
		want               int
	}{
		{"GET", me, "", "", 200}, {"GET", "evil.example", "", "", 403}, {"POST", me, "", good, 403},
		{"POST", me, "1", good, 200}, {"POST", me, "1", good, 400}, {"POST", me, "1", `{"ip":"8.8.8.8"}`, 400},
		{"POST", me, "1", `{"url":"file:///etc/passwd"}`, 400},
	} {
		if got := do(c.m, c.host, c.hdr, c.body); got != c.want {
			t.Errorf("case %d: %d, want %d", i, got, c.want)
		}
	}
	b := &app{path: a.path}
	if err := b.load(); err != nil || len(b.cams) != 1 || b.cams[0].cfg.ID != "kobra-s1" {
		t.Fatalf("settings not kept: %v", err)
	}
	if err := b.remove("kobra-s1"); err != nil || len(b.cams) != 0 {
		t.Fatal(err)
	}
}

func TestBadStream(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "<html>not video at all") }))
	defer s.Close()
	c := newCamera(cameraConfig{Name: "x", URL: s.URL})
	if got, err := c.session(context.Background(), 0); got || err == nil {
		t.Fatal(got, err)
	}
}

// TestDemo keeps simulated printers running for looking at the panel by hand:
// DEMO=60s go test -run TestDemo
func TestDemo(t *testing.T) {
	d, err := time.ParseDuration(os.Getenv("DEMO"))
	if err != nil {
		t.Skip()
	}
	startPrinter(t, "127.0.0.31", "20025", "/flv", "lan", false)
	startPrinter(t, "127.0.0.32", modelKobraX, "/live/demo", "lan", true)
	startPrinter(t, "127.0.0.33", "20025", "/flv", "cloud", false)
	time.Sleep(d)
}
