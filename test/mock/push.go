package mock

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"
)

// Phone receives notifications as a phone does, together with its push service.
type Phone struct {
	*httptest.Server
	Received chan map[string]any
	// Answer is the status that the push service answers with; 0 means 201.
	Answer chan int

	key  *ecdh.PrivateKey
	auth []byte
	jent string // Jentera's public key
}

// NewPhone returns a phone that only accepts messages signed with publicKey.
func NewPhone(publicKey string) (*Phone, error) {
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	p := &Phone{key: key, auth: make([]byte, 16), jent: publicKey, Received: make(chan map[string]any, 20), Answer: make(chan int, 20)}
	_, _ = rand.Read(p.auth)
	p.Server = httptest.NewServer(p)
	return p, nil
}

// Subscription is what the phone's PushSubscription.toJSON() returns.
func (p *Phone) Subscription() (endpoint string, keys map[string]string) {
	b64 := base64.RawURLEncoding
	return p.URL + "/langganan", map[string]string{"p256dh": b64.EncodeToString(p.key.PublicKey().Bytes()), "auth": b64.EncodeToString(p.auth)}
}

func (p *Phone) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	select {
	case status := <-p.Answer:
		w.WriteHeader(status)
		return
	default:
	}
	body, _ := io.ReadAll(r.Body)
	message, err := p.open(body)
	if err == nil {
		err = p.verify(r)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusCreated)
	p.Received <- message
}

// verify checks the VAPID header, RFC 8292.
func (p *Phone) verify(r *http.Request) error {
	token, key, ok := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "vapid t="), ", k=")
	parts := strings.Split(token, ".")
	if !ok || key != p.jent || len(parts) != 3 || r.Header.Get("TTL") == "" || r.Header.Get("Content-Encoding") != "aes128gcm" {
		return errors.New("bad headers")
	}
	point, _ := base64.RawURLEncoding.DecodeString(key)
	public, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		return err
	}
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(signature) != 64 || !ecdsa.Verify(public, digest[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		return errors.New("bad signature")
	}
	var claims struct {
		Aud, Sub string
		Exp      int64
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	if err := json.Unmarshal(raw, &claims); err != nil {
		return err
	}
	if claims.Aud != p.URL || claims.Sub == "" || time.Until(time.Unix(claims.Exp, 0)) > 24*time.Hour {
		return errors.New("bad claims")
	}
	return nil
}

// open decrypts a message, RFC 8291.
func (p *Phone) open(body []byte) (map[string]any, error) {
	if len(body) < 86 || body[20] != 65 {
		return nil, errors.New("bad message")
	}
	salt, size, sender, sealed := body[:16], binary.BigEndian.Uint32(body[16:20]), body[21:86], body[86:]
	if int(size) < len(sealed) {
		return nil, errors.New("more than one record")
	}
	public, err := ecdh.P256().NewPublicKey(sender)
	if err != nil {
		return nil, err
	}
	shared, err := p.key.ECDH(public)
	if err != nil {
		return nil, err
	}
	derive := func(secret, salt []byte, info string, n int) []byte {
		key, e := hkdf.Key(sha256.New, secret, salt, info, n)
		err = errors.Join(err, e)
		return key
	}
	secret := derive(shared, p.auth, "WebPush: info\x00"+string(p.key.PublicKey().Bytes())+string(sender), 32)
	key, nonce := derive(secret, salt, "Content-Encoding: aes128gcm\x00", 16), derive(secret, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, nonce, sealed, nil)
	if err != nil {
		return nil, err
	}
	var message map[string]any
	return message, json.Unmarshal([]byte(strings.TrimRight(string(plain), "\x00\x02")), &message)
}
