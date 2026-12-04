package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/common/requestid"
	"github.com/apimgr/zipcodes/src/database"
)

type simpleContactCaptcha struct {
	db *database.DB
}

type configuredContactCaptcha struct {
	simple   ContactCaptcha
	provider string
	secret   string
	client   *http.Client
}

func NewConfiguredContactCaptcha(simple ContactCaptcha, provider, secret string) ContactCaptcha {
	return configuredContactCaptcha{simple: simple, provider: provider, secret: secret, client: &http.Client{Timeout: 5 * time.Second}}
}

func (captcha configuredContactCaptcha) VerifyContactCaptcha(ctx context.Context, request *http.Request, fields map[string]string) error {
	host, _ := candidateHost(request.Host)
	if strings.HasSuffix(strings.ToLower(host), ".onion") || strings.HasSuffix(strings.ToLower(host), ".i2p") {
		return captcha.simple.VerifyContactCaptcha(ctx, request, fields)
	}
	providerToken := strings.TrimSpace(fields["captcha_response"])
	if providerToken == "" {
		providerToken = strings.TrimSpace(fields["g-recaptcha-response"])
	}
	if providerToken == "" {
		providerToken = strings.TrimSpace(fields["h-captcha-response"])
	}
	if providerToken == "" {
		return captcha.simple.VerifyContactCaptcha(ctx, request, fields)
	}
	if captcha.secret == "" {
		return errors.New("captcha provider is unavailable")
	}
	endpoint := ""
	switch captcha.provider {
	case "recaptcha":
		endpoint = "https://www.google.com/recaptcha/api/siteverify"
	case "hcaptcha":
		endpoint = "https://api.hcaptcha.com/siteverify"
	default:
		return errors.New("captcha provider is unavailable")
	}
	values := url.Values{"secret": {captcha.secret}, "response": {providerToken}}
	if ip := contactClientIP(request); net.ParseIP(ip) != nil {
		values.Set("remoteip", ip)
	}
	verifyRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(values.Encode()))
	if err != nil {
		return err
	}
	verifyRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if requestID := requestid.FromContext(ctx); requestID != "" {
		verifyRequest.Header.Set("X-Request-ID", requestID)
	}
	response, err := captcha.client.Do(verifyRequest)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("captcha verification failed")
	}
	var result struct {
		Success bool `json:"success"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 16*1024)).Decode(&result); err != nil {
		return err
	}
	if !result.Success {
		return errors.New("captcha verification failed")
	}
	return nil
}

func NewSimpleContactCaptcha(db *database.DB) (ContactCaptcha, ContactCaptchaIssuer) {
	captcha := simpleContactCaptcha{db: db}
	return captcha, captcha.IssueContactCaptcha
}

func (captcha simpleContactCaptcha) IssueContactCaptcha(ctx context.Context, request *http.Request) (string, string, error) {
	left, err := cryptographicNumber(1, 20)
	if err != nil {
		return "", "", err
	}
	right, err := cryptographicNumber(1, 20)
	if err != nil {
		return "", "", err
	}
	operator := "+"
	answer := left + right
	if right > left && randomBit() {
		operator = "-"
		answer = right - left
		left, right = right, left
	}
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return "", "", err
	}
	id := hex.EncodeToString(idBytes)
	if err := captcha.db.IssueCaptchaChallenge(ctx, id, fmt.Sprint(answer), time.Now().UTC().Add(10*time.Minute)); err != nil {
		return "", "", err
	}
	language := "en"
	if request != nil {
		language = i18n.FromContext(request.Context())
	}
	question := i18n.T(language, "contact.captcha_question", map[string]any{"left": left, "operator": operator, "right": right})
	return id, question, nil
}

func (captcha simpleContactCaptcha) VerifyContactCaptcha(ctx context.Context, _ *http.Request, fields map[string]string) error {
	if fields["captcha_id"] == "" || fields["captcha_answer"] == "" {
		return errors.New("captcha proof is missing")
	}
	valid, err := captcha.db.ConsumeCaptchaChallenge(ctx, fields["captcha_id"], fields["captcha_answer"], time.Now().UTC())
	if err != nil {
		return err
	}
	if !valid {
		return errors.New("captcha proof is invalid")
	}
	return nil
}

func cryptographicNumber(minimum, maximum int64) (int64, error) {
	value, err := rand.Int(rand.Reader, big.NewInt(maximum-minimum+1))
	if err != nil {
		return 0, err
	}
	return value.Int64() + minimum, nil
}

func randomBit() bool {
	value, err := cryptographicNumber(0, 1)
	return err == nil && value == 1
}
