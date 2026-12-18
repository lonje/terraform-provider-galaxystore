package provider

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// client is the Galaxy Store Developer API (developer.samsung.com/galaxy-store/galaxy-store-developer-api).
type client struct {
	http *http.Client
	api  string

	mu    sync.Mutex // every call: an app has one open update
	token string
}

// apiURL is a variable so a test build can point it at its fake with -ldflags -X.
var apiURL = "https://devapi.samsungapps.com"

func newClient() *client {
	return &client{http: &http.Client{Timeout: 15 * time.Minute}, api: apiURL}
}

func signJWT(account string, keyPEM []byte, now time.Time) (string, error) {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return "", errors.New("the Galaxy Store private key is not PEM text")
	}
	var key *rsa.PrivateKey
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		key, _ = k.(*rsa.PrivateKey)
	} else if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		key = k
	}
	if key == nil {
		return "", errors.New("the Galaxy Store private key is not an RSA key")
	}
	part := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	message := part(map[string]string{"alg": "RS256", "typ": "JWT"}) + "." + part(map[string]any{
		"iss": account, "scopes": []string{"publishing"}, "iat": now.Unix(), "exp": now.Unix() + 1200})
	sum := sha256.Sum256([]byte(message))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", errors.New("signing the Galaxy Store token request failed")
	}
	return message + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// access trades a signed JWT for an access token. Nothing secret goes into an error.
func (c *client) access(ctx context.Context) (string, string, error) {
	account, file := os.Getenv("GALAXY_SERVICE_ACCOUNT_ID"), os.Getenv("GALAXY_PRIVATE_KEY_FILE")
	if account == "" || file == "" {
		return "", "", errors.New("GALAXY_SERVICE_ACCOUNT_ID and GALAXY_PRIVATE_KEY_FILE are not set (./tf reads them from secrets/galaxy/)")
	}
	if c.token != "" {
		return c.token, account, nil
	}
	key, err := os.ReadFile(file)
	if err != nil {
		return "", "", err
	}
	jwt, err := signJWT(account, key, time.Now())
	if err != nil {
		return "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.api+"/auth/accessToken", strings.NewReader("{}"))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+jwt)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	var reply struct {
		Code    string `json:"code"`
		Created struct {
			AccessToken string `json:"accessToken"`
		} `json:"createdItem"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&reply)
	if resp.StatusCode != http.StatusOK || reply.Created.AccessToken == "" {
		return "", "", fmt.Errorf("Galaxy Store sign-in: HTTP %d %s", resp.StatusCode, reply.Code)
	}
	c.token = reply.Created.AccessToken
	return c.token, account, nil
}

// failure finds the error in a reply: the API answers some failures with HTTP 200 and one of two envelopes.
func failure(reply map[string]any) string {
	if code, ok := reply["resultCode"].(string); ok && code != "" && code != "0000" {
		return fmt.Sprint(code, " ", reply["resultMessage"])
	}
	for _, k := range []string{"errorMsg", "errorCode"} {
		if v := reply[k]; v != nil && v != "" {
			return fmt.Sprint(reply["errorCode"], " ", reply["errorMsg"])
		}
	}
	return ""
}

func (c *client) do(ctx context.Context, method, target, contentType string, body io.Reader, size int64) (any, error) {
	token, account, err := c.access(ctx)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(target, "/") {
		target = c.api + target
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	if size > 0 {
		req.ContentLength = size
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("service-account-id", account)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	text, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	where := method + " " + req.URL.Path
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		if len(text) > 800 {
			text = text[:800]
		}
		return nil, fmt.Errorf("%s: HTTP %d %s", where, resp.StatusCode, text)
	}
	if len(bytes.TrimSpace(text)) == 0 {
		return nil, nil
	}
	var reply any
	if err := json.Unmarshal(text, &reply); err != nil {
		return nil, fmt.Errorf("%s: the reply is not JSON: %w", where, err)
	}
	if m, ok := reply.(map[string]any); ok {
		if f := failure(m); f != "" {
			return nil, fmt.Errorf("%s: %s", where, f)
		}
	}
	return reply, nil
}

func (c *client) post(ctx context.Context, path string, in any) (map[string]any, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	reply, err := c.do(ctx, http.MethodPost, path, "application/json", bytes.NewReader(body), 0)
	m, _ := reply.(map[string]any)
	return m, err
}

// info returns the app as Seller Portal holds it: its open update when there is one, else the version for sale.
func (c *client) info(ctx context.Context, content string) (map[string]any, error) {
	reply, err := c.do(ctx, http.MethodGet, "/seller/contentInfo?contentId="+url.QueryEscape(content), "", nil, 0)
	if err != nil {
		return nil, err
	}
	var found map[string]any
	list, ok := reply.([]any)
	if !ok {
		list = []any{reply}
	}
	for _, v := range list {
		m, ok := v.(map[string]any)
		if ok && (found == nil || found["contentStatus"] == "FOR_SALE") {
			found = m
		}
	}
	if found == nil {
		return nil, fmt.Errorf("Seller Portal has no app with the content ID %s", content)
	}
	return found, nil
}

// upload sends one file and returns its key.
func (c *client) upload(ctx context.Context, name string, data io.Reader, size int64) (string, error) {
	session, err := c.post(ctx, "/seller/createUploadSessionId", map[string]any{})
	if err != nil {
		return "", err
	}
	target, _ := session["url"].(string)
	id, _ := session["sessionId"].(string)
	if target == "" || id == "" {
		return "", errors.New("the upload session has no url or sessionId")
	}
	var head bytes.Buffer
	w := multipart.NewWriter(&head)
	w.WriteField("sessionId", id)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, filepath.Base(name)))
	h.Set("Content-Type", "application/octet-stream")
	w.CreatePart(h)
	tail := "\r\n--" + w.Boundary() + "--\r\n"
	body := io.MultiReader(&head, data, strings.NewReader(tail))
	total := int64(head.Len()) + size + int64(len(tail))
	reply, err := c.do(ctx, http.MethodPost, target, w.FormDataContentType(), body, total)
	if err != nil {
		return "", err
	}
	m, _ := reply.(map[string]any)
	key, _ := m["fileKey"].(string)
	if key == "" {
		return "", fmt.Errorf("%s: the upload gave no fileKey", filepath.Base(name))
	}
	return key, nil
}

// echoed are the scalar fields contentUpdate takes that contentInfo gives back. What the API does with a field left
// out is not documented, so every update repeats them and changes only its own.
var echoed = []string{"appTitle", "shortDescription", "longDescription", "newFeature", "ageLimit", "chinaAgeLimit",
	"openSourceURL", "privatePolicyURL", "youTubeURL", "copyrightHolder", "supportEMail", "supportedSiteUrl",
	"standardPrice", "autoAddCountry", "startPublicationDate", "stopPublicationDate", "usExportLaws", "reviewComment",
	"notifyResult", "supportedLanguages"}

func kept(shots any) []any {
	list, _ := shots.([]any)
	out := []any{}
	for _, v := range list {
		if m, ok := v.(map[string]any); ok && m["screenshotPath"] != nil {
			out = append(out, map[string]any{"screenshotPath": m["screenshotPath"], "screenshotKey": nil, "reuseYn": true})
		}
	}
	return out
}

// base is a contentUpdate body that changes nothing.
func base(content string, info map[string]any) map[string]any {
	u := map[string]any{
		"contentId":           content,
		"defaultLanguageCode": info["defaultLanguageCode"],
		"paid":                info["paid"],
		"publicationType":     info["publicationType"],
	}
	if shots := kept(info["screenshots"]); len(shots) > 0 {
		u["screenshots"] = shots
	}
	if u["paid"] == nil {
		u["paid"] = "N"
	}
	if u["publicationType"] == nil {
		u["publicationType"] = "01"
	}
	for _, k := range echoed {
		if info[k] != nil {
			u[k] = info[k]
		}
	}
	if info["privatePolicyURL"] != nil && info["privatePolicyURL"] != "" {
		u["privatePolicyURLYN"] = "Y"
	}
	if countries, ok := info["sellCountryList"].([]any); ok && len(countries) > 0 {
		u["sellCountryList"] = countries
	}
	languages := []any{}
	old, _ := info["addLanguage"].([]any)
	for _, v := range old {
		if m, ok := v.(map[string]any); ok {
			languages = append(languages, map[string]any{"languagecode": m["languagecode"], "appTitle": m["appTitle"],
				"description": m["description"], "newFeature": m["newFeature"], "screenshots": kept(m["screenshots"])})
		}
	}
	if len(languages) > 0 {
		u["addLanguage"] = languages
	}
	return u
}
