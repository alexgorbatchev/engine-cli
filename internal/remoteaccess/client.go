package remoteaccess

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	devicePath   = "/api/device/v1/"
	requestLimit = 15 * time.Second
	maxReply     = 256 << 10
)

// Failure is a stable code. It never carries a server's own text.
type Failure string

func (f Failure) Error() string { return string(f) }

const (
	ErrUnreachable     Failure = "remote_unreachable"
	ErrAlreadyEnrolled Failure = "device_already_enrolled"
	ErrRemoved         Failure = "device_revoked"
	ErrNotEnrolled     Failure = "device_not_enrolled"
	ErrAccountChanged  Failure = "enrollment_account_changed"
	ErrNoEnrollment    Failure = "enrollment_not_found"
	ErrInvalidOrigin   Failure = "invalid_origin"
	ErrUnreadableState Failure = "remote_state_unreadable"
	ErrNoLibraries     Failure = "libraries_required"
)

var failureCode = regexp.MustCompile(`^[a-z_]{1,64}$`)

type client struct {
	origin string
	http   *http.Client
}

func newClient(origin string) (*client, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || origin != u.Scheme+"://"+u.Host {
		return nil, ErrInvalidOrigin
	}
	// Plain HTTP is only for a service under development on this computer.
	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"
	if u.Scheme != "https" && (u.Scheme != "http" || !local) {
		return nil, ErrInvalidOrigin
	}
	return &client{origin: origin, http: &http.Client{
		Timeout:       requestLimit,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// signedMessage is the text defined by the service's remote access contract.
func signedMessage(origin, method, path, challenge string, body []byte) []byte {
	digest := sha256.Sum256(body)
	return []byte(strings.Join([]string{"engine-device-v1", origin, method, path, challenge, hex.EncodeToString(digest[:])}, "\n"))
}

func (c *client) headers(ctx context.Context, key ed25519.PrivateKey, method, path string, body []byte) (http.Header, error) {
	var issued struct{ Challenge string }
	if err := c.send(ctx, http.MethodPost, devicePath+"challenge", nil, nil, &issued); err != nil {
		return nil, err
	}
	signature := ed25519.Sign(key, signedMessage(c.origin, method, path, issued.Challenge, body))
	header := http.Header{}
	header.Set("Engine-Device-Key", base64.RawURLEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))
	header.Set("Engine-Device-Challenge", issued.Challenge)
	header.Set("Engine-Device-Signature", base64.RawURLEncoding.EncodeToString(signature))
	return header, nil
}

func (c *client) post(ctx context.Context, key ed25519.PrivateKey, action string, request, reply any) error {
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	path := devicePath + action
	header, err := c.headers(ctx, key, http.MethodPost, path, body)
	if err != nil {
		return err
	}
	return c.send(ctx, http.MethodPost, path, header, body, reply)
}

func (c *client) send(ctx context.Context, method, path string, header http.Header, body []byte, reply any) error {
	request, err := http.NewRequestWithContext(ctx, method, c.origin+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if header != nil {
		request.Header = header
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return ErrUnreachable
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxReply))
	if err != nil {
		return ErrUnreachable
	}
	if response.StatusCode == http.StatusOK && json.Unmarshal(data, reply) == nil {
		return nil
	}
	return refusal(response.StatusCode, data)
}

func refusal(status int, data []byte) Failure {
	var refused struct{ Error struct{ Code string } }
	if status >= 400 && status < 500 && json.Unmarshal(data, &refused) == nil && failureCode.MatchString(refused.Error.Code) {
		return Failure(refused.Error.Code)
	}
	return ErrUnreachable
}
