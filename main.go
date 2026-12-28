// Kamera Anycubic → OBS / Streamlabs.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

type app struct {
	mu   sync.Mutex
	path string
	port string
	cams []*camera
}

func (a *app) load() error {
	b, err := os.ReadFile(a.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var list []cameraConfig
	if err := json.Unmarshal(b, &list); err != nil {
		return because(err, "uszkodzony plik ustawień "+a.path, "damaged settings file "+a.path)
	}
	for _, c := range list {
		a.cams = append(a.cams, newCamera(c))
	}
	return nil
}

func (a *app) save() error {
	list := []cameraConfig{}
	for _, c := range a.cams {
		list = append(list, c.cfg)
	}
	b, _ := json.MarshalIndent(list, "", "  ")
	if err := os.MkdirAll(filepath.Dir(a.path), 0o755); err != nil {
		return err
	}
	tmp := a.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, a.path)
}

func (a *app) find(id string) *camera {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.cams {
		if c.cfg.ID == id {
			return c
		}
	}
	return nil
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

func (a *app) add(c cameraConfig) (cameraConfig, error) {
	c.Name, c.IP, c.URL = strings.TrimSpace(c.Name), strings.TrimSpace(c.IP), strings.TrimSpace(c.URL)
	if c.URL != "" {
		u, err := url.Parse(c.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return c, say("adres strumienia musi zaczynać się od http://", "the stream address must start with http://")
		}
		c.IP = ""
	} else {
		ip := net.ParseIP(c.IP).To4()
		if ip == nil || !(ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLoopback()) {
			return c, say("podaj adres IP drukarki z sieci domowej, na przykład 192.168.1.50", "enter the printer's IP address on your home network, for example 192.168.1.50")
		}
		c.IP = ip.String()
	}
	if c.Name == "" {
		c.Name = "Kamera"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	slug := strings.Trim(notSlug.ReplaceAllString(strings.ToLower(strings.TrimPrefix(c.Name, "Anycubic ")), "-"), "-")
	if slug == "" {
		slug = "kamera"
	}
	c.ID = slug
	for n := 2; slices.ContainsFunc(a.cams, func(x *camera) bool { return x.cfg.ID == c.ID }); n++ {
		c.ID = fmt.Sprintf("%s-%d", slug, n)
	}
	for _, x := range a.cams {
		if x.cfg.IP == c.IP && x.cfg.URL == c.URL {
			return c, say("ta kamera jest już na liście", "this camera is already on the list")
		}
	}
	a.cams = append(a.cams, newCamera(c))
	if err := a.save(); err != nil {
		a.cams = a.cams[:len(a.cams)-1]
		return c, err
	}
	return c, nil
}

func (a *app) remove(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	i := slices.IndexFunc(a.cams, func(c *camera) bool { return c.cfg.ID == id })
	if i < 0 {
		return say("nie ma takiej kamery", "there is no such camera")
	}
	a.cams[i].close()
	a.cams = slices.Delete(a.cams, i, i+1)
	return a.save()
}

type found struct {
	IP    string `json:"ip"`
	Name  string `json:"name"`
	Mode  string `json:"mode"` // lan, cloud, old
	Known bool   `json:"known"`
}

// scan looks for Anycubic printers in the /24 around each private address of this computer.
func scan(ctx context.Context) []found {
	var ips []string
	addrs, _ := net.InterfaceAddrs()
	for _, ad := range addrs {
		n, ok := ad.(*net.IPNet)
		if !ok || n.IP.To4() == nil || !n.IP.IsPrivate() {
			continue
		}
		ip := n.IP.To4()
		for i := 1; i < 255; i++ {
			ips = append(ips, fmt.Sprintf("%d.%d.%d.%d", ip[0], ip[1], ip[2], i))
		}
	}
	slices.Sort(ips)
	ips = slices.Compact(ips)
	out := []found{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 100)
	for _, ip := range ips {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			conn, err := (&net.Dialer{Timeout: 1500 * time.Millisecond}).DialContext(ctx, "tcp", net.JoinHostPort(ip, infoPort))
			if err != nil {
				return
			}
			conn.Close()
			p, err := fetchInfo(ctx, ip)
			if err != nil {
				return
			}
			mu.Lock()
			out = append(out, describe(ip, p))
			mu.Unlock()
		}()
	}
	wg.Wait()
	slices.SortFunc(out, func(x, y found) int { return strings.Compare(x.IP, y.IP) })
	return out
}

func describe(ip string, p *printerInfo) found {
	f := found{IP: ip, Name: p.ModelName, Mode: "lan"}
	if f.Name == "" {
		f.Name = "Anycubic " + ip
	}
	if p.CtrlType == "cloud" {
		f.Mode = "cloud"
	} else if !p.signed() {
		f.Mode = "old"
	}
	return f
}

func reply(w http.ResponseWriter, r *http.Request, v any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		v = map[string]string{"error": translate(err, r.Header.Get("X-Lang"))}
	}
	json.NewEncoder(w).Encode(v)
}

func (a *app) handler() http.Handler {
	m := http.NewServeMux()
	page := func(name, kind string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, err := webFS.ReadFile("web/" + name)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", kind)
			w.Header().Set("Cache-Control", "no-cache")
			w.Write(b)
		}
	}
	m.HandleFunc("GET /{$}", page("index.html", "text/html; charset=utf-8"))
	m.HandleFunc("GET /view/{id}", page("view.html", "text/html; charset=utf-8"))
	m.HandleFunc("GET /mpegts.js", page("mpegts.js", "text/javascript; charset=utf-8"))
	m.HandleFunc("GET /mpegts.LICENSE.txt", page("mpegts.LICENSE.txt", "text/plain; charset=utf-8"))
	m.HandleFunc("GET /cam/{file}", a.stream)
	m.HandleFunc("GET /api/cameras", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		cams := slices.Clone(a.cams)
		a.mu.Unlock()
		list := []cameraStatus{}
		for _, c := range cams {
			list = append(list, c.status(r.Header.Get("X-Lang")))
		}
		reply(w, r, list, nil)
	})
	m.HandleFunc("POST /api/cameras", func(w http.ResponseWriter, r *http.Request) {
		var c cameraConfig
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&c); err != nil {
			reply(w, r, nil, say("nieprawidłowe dane", "invalid data"))
			return
		}
		c, err := a.add(c)
		reply(w, r, c, err)
	})
	m.HandleFunc("DELETE /api/cameras/{id}", func(w http.ResponseWriter, r *http.Request) {
		reply(w, r, map[string]bool{"ok": true}, a.remove(r.PathValue("id")))
	})
	m.HandleFunc("POST /api/scan", func(w http.ResponseWriter, r *http.Request) {
		list := scan(r.Context())
		a.mu.Lock()
		for i := range list {
			list[i].Known = slices.ContainsFunc(a.cams, func(c *camera) bool { return c.cfg.IP == list[i].IP })
		}
		a.mu.Unlock()
		reply(w, r, list, nil)
	})
	return a.guard(m)
}

// guard keeps other websites open in the browser from using this local server:
// the Host check stops DNS rebinding, the custom header forces a CORS preflight.
func (a *app) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "127.0.0.1:"+a.port && r.Host != "localhost:"+a.port {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" && r.Header.Get("X-Kamera") != "1" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

func (a *app) stream(w http.ResponseWriter, r *http.Request) {
	id, ok := strings.CutSuffix(r.PathValue("file"), ".flv")
	c := a.find(id)
	if !ok || c == nil {
		http.NotFound(w, r)
		return
	}
	v, ready := c.join()
	defer c.leave(v)
	select {
	case <-ready:
	case <-r.Context().Done():
		return
	case <-time.After(25 * time.Second):
		http.Error(w, "kamera niedostępna / camera not available", http.StatusServiceUnavailable) // OBS retries
		return
	}
	w.Header().Set("Content-Type", "video/x-flv")
	w.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(w)
	for {
		select {
		case <-r.Context().Done():
			return
		case b, ok := <-v.ch:
			if !ok {
				return
			}
			rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
			if _, err := w.Write(b); err != nil {
				return
			}
			if len(v.ch) == 0 {
				rc.Flush()
			}
		}
	}
}

func openBrowser(u string) {
	switch runtime.GOOS {
	case "windows":
		exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	case "darwin":
		exec.Command("open", u).Start()
	default:
		exec.Command("xdg-open", u).Start()
	}
}

func main() {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	port := flag.String("port", "18980", "port panelu i strumieni")
	conf := flag.String("config", filepath.Join(dir, "KameraAnycubicLAN", "kamery.json"), "plik ustawień")
	quiet := flag.Bool("bez-okna", false, "nie otwieraj panelu w przeglądarce")
	flag.Parse()

	a := &app{path: *conf, port: *port}
	home := "http://127.0.0.1:" + *port + "/"
	ln, err := net.Listen("tcp", "127.0.0.1:"+*port)
	if err != nil {
		if resp, e := lanHTTP.Get(home + "api/cameras"); e == nil && resp.StatusCode == 200 {
			fmt.Println("Program już działa. Otwieram panel. / Already running. Opening the panel.")
			if !*quiet {
				openBrowser(home)
			}
			return
		}
		fatal(because(err, "port "+*port+" jest zajęty", "port "+*port+" is in use"))
	}
	if err := a.load(); err != nil {
		fatal(err)
	}
	fmt.Println("Kamera Anycubic dla OBS i Streamlabs / Anycubic camera for OBS and Streamlabs")
	fmt.Println("Panel: " + home)
	fmt.Println("Zostaw to okno otwarte, dopóki używasz kamery. Zamknięcie okna kończy program.")
	fmt.Println("Keep this window open while you use the camera. Closing it stops the program.")
	if !*quiet {
		openBrowser(home)
	}
	srv := &http.Server{Handler: a.handler(), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.Serve(ln))
}

func fatal(err error) {
	fmt.Println("Błąd:", err)
	fmt.Println("Error:", translate(err, "en"))
	fmt.Println("Naciśnij Enter, aby zamknąć. / Press Enter to close.")
	fmt.Scanln()
	os.Exit(1)
}
