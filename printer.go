package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

const (
	infoPort     = "18910"
	cameraPort   = "18088"
	modelKobraX  = "20030"
	topicPrefix  = "anycubic/anycubicCloud/v1/"
	randAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
)

var errCloud = say("drukarka jest w trybie chmury: włącz tryb LAN na jej ekranie", "the printer is in cloud mode: turn on LAN mode on its screen")
var errOld = say("ta drukarka nie udostępnia sterowania kamerą w sieci lokalnej", "this printer offers no camera control on the local network")

// lanHTTP never uses a system proxy and never follows redirects off the printer.
var lanHTTP = &http.Client{
	Transport: &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 4 * time.Second}).DialContext,
		ResponseHeaderTimeout: 8 * time.Second,
		DisableKeepAlives:     true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type printerInfo struct {
	CtrlType  string          `json:"ctrlType"`
	Token     string          `json:"token"`
	CtrlURL   string          `json:"ctrlInfoUrl"`
	ModelRaw  json.RawMessage `json:"modelId"` // string on some firmware, number on other
	ModelName string          `json:"modelName"`
	Name      string          `json:"deviceName"`
	StreamURL string          `json:"rtspUrl"`
}

func (p *printerInfo) model() string { return strings.Trim(string(p.ModelRaw), `" `) }
func (p *printerInfo) signed() bool {
	return len(p.Token) >= 32 && p.CtrlURL != "" && p.model() != "" && p.model() != "null"
}

func fetchInfo(ctx context.Context, ip string) (*printerInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var p printerInfo
	if err := getJSON(ctx, "GET", "http://"+net.JoinHostPort(ip, infoPort)+"/info", &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func getJSON(ctx context.Context, method, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return err
	}
	resp, err := lanHTTP.Do(req)
	if err != nil {
		// The URL can carry a token, so keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return because(err, "brak odpowiedzi drukarki", "no answer from the printer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return say(fmt.Sprintf("drukarka odpowiedziała kodem %d", resp.StatusCode), fmt.Sprintf("the printer answered with code %d", resp.StatusCode))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

// onHost keeps the port and path of a URL the printer announced but pins the
// host to the address the user configured.
func onHost(raw, ip, defaultPort string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", say("drukarka podała nieprawidłowy adres", "the printer gave an invalid address")
	}
	port := u.Port()
	if port == "" {
		port = defaultPort
	}
	u.Host = net.JoinHostPort(ip, port)
	u.User = nil
	return u.String(), nil
}

func md5hex(s string) string { h := md5.Sum([]byte(s)); return hex.EncodeToString(h[:]) }

func randString(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	for i := range b {
		b[i] = randAlphabet[int(b[i])%len(randAlphabet)]
	}
	return string(b)
}

type credentials struct {
	Broker   string `json:"broker"`
	Username string `json:"username"`
	Password string `json:"password"`
	DeviceID string `json:"deviceId"`
	Cert     string `json:"devicecrt"`
	Key      string `json:"devicepk"`
}

func handshake(ctx context.Context, ip string, p *printerInfo) (*credentials, error) {
	if p.CtrlType == "cloud" {
		return nil, errCloud
	}
	if !p.signed() {
		return nil, errOld
	}
	ctrl, err := onHost(p.CtrlURL, ip, infoPort)
	if err != nil {
		return nil, err
	}
	ts, nonce := fmt.Sprint(time.Now().UnixMilli()), randString(6)
	sign := md5hex(md5hex(p.Token[:16]) + ts + nonce)
	ctrl += "?ts=" + ts + "&nonce=" + nonce + "&sign=" + sign + "&did=" + randString(32)
	var r struct {
		Code int `json:"code"`
		Data struct {
			Info  string `json:"info"`
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := getJSON(ctx, "POST", ctrl, &r); err != nil {
		return nil, err
	}
	if r.Code != 200 {
		return nil, say(fmt.Sprintf("drukarka odrzuciła połączenie (kod %d)", r.Code), fmt.Sprintf("the printer refused the connection (code %d)", r.Code))
	}
	plain, err := decryptCBC(r.Data.Info, p.Token[16:32], r.Data.Token)
	if err != nil {
		return nil, err
	}
	var c credentials
	if err := json.Unmarshal(plain, &c); err != nil || c.Broker == "" || c.DeviceID == "" {
		return nil, say("niezrozumiała odpowiedź drukarki", "the printer's answer was not understood")
	}
	return &c, nil
}

func decryptCBC(b64, key, ivSrc string) ([]byte, error) {
	bad := say("nie udało się odszyfrować odpowiedzi drukarki", "the printer's answer could not be decrypted")
	ct, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(ct) == 0 || len(ct)%16 != 0 {
		return nil, bad
	}
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		return nil, bad
	}
	iv := make([]byte, 16)
	copy(iv, ivSrc)
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(ct, ct)
	n := int(ct[len(ct)-1])
	if n < 1 || n > 16 {
		return nil, bad
	}
	return ct[:len(ct)-n], nil
}

// control is the MQTT session used only to switch the camera on.
type control struct {
	c     mqtt.Client
	topic string
	urls  chan string
}

func openControl(ctx context.Context, ip string) (*control, error) {
	p, err := fetchInfo(ctx, ip) // tokens rotate, so always start from a fresh one
	if err != nil {
		return nil, err
	}
	cr, err := handshake(ctx, ip, p)
	if err != nil {
		return nil, err
	}
	broker, err := onHost(cr.Broker, ip, "9883")
	if err != nil {
		return nil, err
	}
	scheme := "ssl://"
	if strings.HasPrefix(cr.Broker, "mqtt://") {
		scheme = "tcp://"
	}
	bu, _ := url.Parse(broker)

	// The printer's certificate is self-signed for an arbitrary name, so there
	// is nothing to verify it against.
	tc := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
	for _, s := range append(tls.CipherSuites(), tls.InsecureCipherSuites()...) {
		tc.CipherSuites = append(tc.CipherSuites, s.ID)
	}
	if kp, err := tls.X509KeyPair([]byte(cr.Cert), []byte(cr.Key)); err == nil {
		tc.Certificates = []tls.Certificate{kp}
	}

	k := &control{topic: topicPrefix + "web/printer/" + p.model() + "/" + cr.DeviceID + "/", urls: make(chan string, 1)}
	o := mqtt.NewClientOptions().AddBroker(scheme + bu.Host).
		SetClientID("obs-" + strings.ToLower(randString(12))).
		SetUsername(cr.Username).SetPassword(cr.Password).
		SetTLSConfig(tc).SetProtocolVersion(4).
		SetConnectTimeout(12 * time.Second).SetKeepAlive(45 * time.Second).
		SetAutoReconnect(false).SetConnectRetry(false)
	k.c = mqtt.NewClient(o)
	if err := wait(k.c.Connect()); err != nil {
		return nil, because(err, "połączenie sterujące z drukarką", "control connection to the printer")
	}
	reports := topicPrefix + "printer/public/" + p.model() + "/" + cr.DeviceID + "/info/report"
	err = wait(k.c.Subscribe(reports, 0, func(_ mqtt.Client, m mqtt.Message) {
		var r struct {
			Data struct {
				URLs struct {
					Stream string `json:"rtspUrl"`
				} `json:"urls"`
			} `json:"data"`
		}
		if json.Unmarshal(m.Payload(), &r) == nil && r.Data.URLs.Stream != "" {
			select {
			case k.urls <- r.Data.URLs.Stream:
			default:
			}
		}
	}))
	if err != nil {
		k.close()
		return nil, err
	}
	return k, nil
}

func wait(t mqtt.Token) error {
	if !t.WaitTimeout(15 * time.Second) {
		return say("przekroczono czas oczekiwania", "timed out")
	}
	return t.Error()
}

func (k *control) send(kind, action string) error {
	b, _ := json.Marshal(map[string]any{
		"type": kind, "action": action, "timestamp": time.Now().UnixMilli(),
		"msgid": uuid4(), "data": nil,
	})
	return wait(k.c.Publish(k.topic+kind, 1, false, b))
}

func (k *control) startCamera() error { return k.send("video", "startCapture") }

// streamURL asks the printer for its current stream address; "" when it stays silent.
func (k *control) streamURL(ctx context.Context) string {
	select {
	case <-k.urls:
	default:
	}
	if k.send("info", "query") != nil {
		return ""
	}
	select {
	case u := <-k.urls:
		return u
	case <-time.After(5 * time.Second):
	case <-ctx.Done():
	}
	return ""
}

func (k *control) close() { k.c.Disconnect(100) }

func uuid4() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6], b[8] = b[6]&15|64, b[8]&63|128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
