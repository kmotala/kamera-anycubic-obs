package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

var (
	firstFrameWait = 10 * time.Second // no picture within this time: switch the camera on
	stallLimit     = 12 * time.Second // a silent stream is treated as broken
	idleLimit      = 20 * time.Second // disconnect from the printer after the last viewer leaves
	keepaliveEvery = 20 * time.Second
	dropViewers    = 15 * time.Second // after this outage let OBS reconnect on its own
)

const maxCached = 8 << 20

type cameraConfig struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	IP   string `json:"ip,omitempty"`
	URL  string `json:"url,omitempty"` // manual HTTP-FLV address instead of a printer
}

type viewer struct {
	ch   chan []byte
	base uint32
}

// camera holds one connection to the printer and shares it with any number of viewers.
type camera struct {
	cfg cameraConfig

	mu      sync.Mutex
	viewers map[*viewer]struct{}
	cancel  context.CancelFunc // non-nil while the worker runs
	gen     int
	idle    *time.Timer
	state   string
	lastErr error
	ready   chan struct{} // closed once a picture can be shown

	script, conf *flvTag
	gop          []*flvTag
	gopBytes     int
	start        time.Time
	offset       int64
	lastTS       int64
	resync       bool
	frames       []time.Time
}

func newCamera(c cameraConfig) *camera {
	return &camera{cfg: c, viewers: map[*viewer]struct{}{}, state: "idle", ready: make(chan struct{}), start: time.Now()}
}

func (c *camera) join() (*viewer, <-chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := &viewer{ch: make(chan []byte, 1024)}
	if c.idle != nil {
		c.idle.Stop()
		c.idle = nil
	}
	if c.cancel == nil {
		ctx, cancel := context.WithCancel(context.Background())
		c.cancel = cancel
		c.gen++
		go c.run(ctx, c.gen)
	}
	if c.hasPicture() {
		c.attach(v)
	}
	c.viewers[v] = struct{}{}
	return v, c.ready
}

func (c *camera) hasPicture() bool { return c.conf != nil && len(c.gop) > 0 }

// attach sends the parameters and pictures since the last keyframe. Their
// timestamps are squeezed together so the player catches up at once instead of
// staying a whole keyframe interval behind.
func (c *camera) attach(v *viewer) {
	b := append([]byte(nil), flvHeader...)
	if c.script != nil {
		b = append(b, c.script.encode(0)...)
	}
	b = append(b, c.conf.encode(0)...)
	for i, t := range c.gop {
		b = append(b, t.encode(uint32(i))...)
	}
	v.base = c.gop[len(c.gop)-1].ts - uint32(len(c.gop)-1)
	v.ch <- b
}

func (c *camera) leave(v *viewer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drop(v)
}

func (c *camera) drop(v *viewer) {
	if _, ok := c.viewers[v]; !ok {
		return
	}
	delete(c.viewers, v)
	close(v.ch)
	if len(c.viewers) == 0 && c.cancel != nil && c.idle == nil {
		c.idle = time.AfterFunc(idleLimit, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if len(c.viewers) == 0 {
				c.stopLocked()
			}
		})
	}
}

func (c *camera) stopLocked() {
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	c.idle = nil
	c.state, c.lastErr = "idle", nil
	c.reset()
}

func (c *camera) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for v := range c.viewers {
		c.drop(v)
	}
	if c.idle != nil {
		c.idle.Stop()
	}
	c.stopLocked()
}

// reset forgets the cached picture; a new one starts with fresh parameters.
func (c *camera) reset() {
	if c.hasPicture() {
		c.ready = make(chan struct{})
	}
	c.script, c.conf, c.gop, c.gopBytes, c.frames = nil, nil, nil, 0, nil
}

func (c *camera) push(t *flvTag) {
	switch {
	case t.kind == tagScript:
		c.script = t
		return
	case t.kind != tagVideo:
		return
	}
	now := time.Since(c.start).Milliseconds()
	ts := int64(t.ts) + c.offset
	// The printer's own clock is used for smooth motion, but never allowed to
	// run away from real time (reboots, or a declared frame rate that is wrong).
	if d := ts - now; c.resync || d > 1500 || d < -1500 {
		c.offset = now - int64(t.ts)
		ts = now
		c.resync = false
	}
	if ts <= c.lastTS {
		ts = c.lastTS + 1
	}
	if t.config() {
		c.conf, c.gop, c.gopBytes = t, nil, 0
		t.ts = uint32(c.lastTS)
	} else {
		c.lastTS = ts
		t.ts = uint32(ts)
		c.frames = append(c.frames, time.Now())
		for len(c.frames) > 1 && time.Since(c.frames[0]) > 5*time.Second {
			c.frames = c.frames[1:]
		}
		if t.keyframe() {
			c.gop, c.gopBytes = nil, 0
		} else if len(c.gop) == 0 {
			// Without a keyframe a new viewer cannot start; existing ones can go on.
			c.broadcast(t)
			return
		}
		c.gop = append(c.gop, t)
		c.gopBytes += len(t.data)
		if c.gopBytes > maxCached {
			c.gop, c.gopBytes = nil, 0
		}
	}
	started := c.broadcast(t)
	if c.hasPicture() {
		c.state, c.lastErr = "live", nil
		select {
		case <-c.ready:
		default:
			close(c.ready)
		}
		for v := range c.viewers {
			if v.base == 0 && len(v.ch) == 0 && !started[v] {
				c.attach(v)
			}
		}
	}
}

// broadcast returns the viewers that already receive the stream.
func (c *camera) broadcast(t *flvTag) map[*viewer]bool {
	started := map[*viewer]bool{}
	for v := range c.viewers {
		if v.base == 0 {
			continue
		}
		started[v] = true
		ts := uint32(0)
		if t.ts > v.base {
			ts = t.ts - v.base
		}
		select {
		case v.ch <- t.encode(ts):
		default:
			c.drop(v) // too slow; OBS reconnects
		}
	}
	return started
}

func (c *camera) setState(gen int, state string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen || c.cancel == nil {
		return
	}
	c.state = state
	if err != nil {
		if c.lastErr == nil || c.lastErr.Error() != err.Error() {
			log.Printf("[%s] %v", c.cfg.Name, err)
		}
		c.lastErr = err
	}
}

func (c *camera) run(ctx context.Context, gen int) {
	delay := time.Second
	var down time.Time
	for ctx.Err() == nil {
		c.setState(gen, "connecting", nil)
		got, err := c.session(ctx, gen)
		if ctx.Err() != nil {
			return
		}
		if got || down.IsZero() {
			down = time.Now()
			delay = time.Second
		}
		c.setState(gen, "error", err)
		c.mu.Lock()
		if gen == c.gen {
			c.reset()
			if time.Since(down) > dropViewers {
				for v := range c.viewers {
					if v.base != 0 { // the ones still waiting for a first picture may stay
						c.drop(v)
					}
				}
			}
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, 10*time.Second)
	}
}

// session plays the stream until it breaks. The plain address is tried first,
// because the camera is often already on; only then is the printer asked to start it.
func (c *camera) session(ctx context.Context, gen int) (got bool, err error) {
	if c.cfg.URL != "" {
		return c.play(ctx, gen, c.cfg.URL, nil)
	}
	info, err := fetchInfo(ctx, c.cfg.IP)
	if err != nil {
		return false, err
	}
	stream := info.StreamURL
	if stream == "" {
		stream = "http://" + net.JoinHostPort(c.cfg.IP, cameraPort) + "/flv"
	}
	keep := func(ctx context.Context) {}
	if info.CtrlType != "cloud" && info.signed() && info.model() != modelKobraX {
		keep = c.keepalive
	}
	if stream, err = onHost(stream, c.cfg.IP, cameraPort); err != nil {
		return false, err
	}
	got, err = c.play(ctx, gen, stream, keep)
	if got || ctx.Err() != nil {
		return got, err
	}

	k, kerr := openControl(ctx, c.cfg.IP)
	if kerr != nil {
		if errors.Is(kerr, errCloud) || errors.Is(kerr, errOld) {
			return false, kerr
		}
		return false, because(kerr, translate(err, "pl"), translate(err, "en"))
	}
	defer k.close()
	if err := k.startCamera(); err != nil {
		return false, err
	}
	for i := 0; i < 3 && !got && ctx.Err() == nil; i++ {
		if u := k.streamURL(ctx); u != "" { // the token in the address can change
			if u, e := onHost(u, c.cfg.IP, cameraPort); e == nil {
				stream = u
			}
		}
		got, err = c.play(ctx, gen, stream, keep)
	}
	return got, err
}

// keepalive repeats the start command: some models cut the frame rate after a
// while, and closing the slicer's preview switches the camera off.
func (c *camera) keepalive(ctx context.Context) {
	var k *control
	defer func() {
		if k != nil {
			k.close()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(keepaliveEvery):
		}
		if k == nil {
			k, _ = openControl(ctx, c.cfg.IP)
		}
		if k != nil && k.startCamera() != nil {
			k.close()
			k = nil
		}
	}
}

func (c *camera) play(parent context.Context, gen int, stream string, keep func(context.Context)) (got bool, err error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	watchdog := time.AfterFunc(firstFrameWait, cancel)
	defer watchdog.Stop()
	defer func() {
		if err != nil && ctx.Err() != nil && parent.Err() == nil {
			err = say("kamera nie wysyła obrazu", "the camera sends no picture")
		}
	}()

	req, err := http.NewRequestWithContext(ctx, "GET", stream, nil)
	if err != nil {
		return false, say("nieprawidłowy adres strumienia", "invalid stream address")
	}
	resp, err := lanHTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // do not log the stream token
			err = ue.Err
		}
		return false, because(err, "strumień kamery niedostępny", "camera stream not available")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 206 {
		return false, say(fmt.Sprintf("strumień kamery: kod %d", resp.StatusCode), fmt.Sprintf("camera stream: code %d", resp.StatusCode))
	}
	r, err := newFLVReader(resp.Body)
	if err != nil {
		return false, err
	}
	c.mu.Lock()
	c.resync = true
	c.mu.Unlock()
	for {
		t, err := r.next()
		if err != nil {
			return got, because(err, "strumień przerwany", "stream interrupted")
		}
		c.mu.Lock()
		if gen != c.gen || parent.Err() != nil {
			c.mu.Unlock()
			return got, context.Canceled
		}
		c.push(t)
		live := c.hasPicture()
		c.mu.Unlock()
		if t.kind == tagVideo && live {
			watchdog.Reset(stallLimit)
			if !got {
				got = true
				if keep != nil {
					go keep(ctx)
				}
			}
		}
	}
}

type cameraStatus struct {
	cameraConfig
	State   string  `json:"state"`
	Error   string  `json:"error"`
	Viewers int     `json:"viewers"`
	FPS     float64 `json:"fps"`
}

func (c *camera) status(lang string) cameraStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := cameraStatus{cameraConfig: c.cfg, State: c.state, Viewers: len(c.viewers)}
	if c.lastErr != nil {
		s.Error = translate(c.lastErr, lang)
	}
	if n := len(c.frames); n > 1 && c.state == "live" {
		if d := time.Since(c.frames[0]).Seconds(); d > 0 {
			s.FPS = float64(n-1) / d
		}
	}
	return s
}
