package provider

import (
	"archive/zip"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// fake is the part of the Galaxy Store Developer API the provider uses, for one app.
type fake struct {
	key       *rsa.PublicKey
	url       string
	info      map[string]any
	update    map[string]any
	uploads   []string
	nextCode  string
	submitted int
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if r.URL.Path == "/auth/accessToken" {
		p := strings.Split(bearer, ".")
		sum := sha256.Sum256([]byte(p[0] + "." + p[1]))
		sig, _ := base64.RawURLEncoding.DecodeString(p[2])
		if rsa.VerifyPKCS1v15(f.key, crypto.SHA256, sum[:], sig) != nil {
			w.WriteHeader(422)
			return
		}
		reply(map[string]any{"ok": true, "createdItem": map[string]string{"accessToken": "tok"}})
		return
	}
	if bearer != "tok" || r.Header.Get("service-account-id") != "acc" {
		w.WriteHeader(401)
		return
	}
	body := map[string]any{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		json.NewDecoder(r.Body).Decode(&body)
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /seller/contentInfo":
		reply([]any{f.info})
	case "POST /seller/createUploadSessionId":
		reply(map[string]string{"url": f.url + "/upload", "sessionId": "s1"})
	case "POST /upload":
		file, h, err := r.FormFile("file")
		if err != nil || r.FormValue("sessionId") != "s1" || r.ContentLength < 0 {
			reply(map[string]any{"errorCode": "7001", "errorMsg": "no file"})
			return
		}
		b, _ := io.ReadAll(file)
		f.uploads = append(f.uploads, fmt.Sprint(h.Filename, ":", len(b)))
		reply(map[string]any{"fileKey": "key-" + h.Filename, "errorCode": nil, "errorMsg": nil})
	case "POST /seller/contentUpdate":
		f.update = body
		f.info["contentStatus"] = "REGISTERING"
		for k, v := range body {
			f.info[k] = v
		}
		reply(map[string]any{"contentStatus": "REGISTERING", "errorCode": nil, "errorMsg": nil})
	case "POST /seller/v2/content/binary":
		list := f.info["binaryList"].([]any)
		f.info["binaryList"] = append(list, map[string]any{"binarySeq": "9", "versionCode": f.nextCode})
		reply(map[string]any{"resultCode": "0000", "data": map[string]string{"binarySeq": "9"}})
	case "DELETE /seller/v2/content/binary":
		keep := []any{}
		for _, b := range f.info["binaryList"].([]any) {
			if b.(map[string]any)["binarySeq"] != r.URL.Query().Get("binarySeq") {
				keep = append(keep, b)
			}
		}
		f.info["binaryList"] = keep
		reply(map[string]any{"resultCode": "0000"})
	case "POST /seller/contentSubmit":
		f.submitted++
		w.WriteHeader(204)
	default:
		w.WriteHeader(404)
	}
}

func setup(t *testing.T) (*fake, *client) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	file := filepath.Join(t.TempDir(), "key.pem")
	os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)
	t.Setenv("GALAXY_SERVICE_ACCOUNT_ID", "acc")
	t.Setenv("GALAXY_PRIVATE_KEY_FILE", file)
	f := &fake{key: &key.PublicKey, info: map[string]any{"contentStatus": "FOR_SALE", "defaultLanguageCode": "ENG",
		"paid": "N", "publicationType": "03", "appTitle": "Old", "ageLimit": "0", "usExportLaws": true,
		"screenshots":     []any{map[string]any{"screenshotPath": "https://img/1.png", "reuseYn": true}},
		"sellCountryList": []any{map[string]any{"countryCode": "USA", "price": "0"}},
		"addLanguage": []any{map[string]any{"languagecode": "DEU", "appTitle": "Alt", "description": "alt", "newFeature": "neu",
			"screenshots": []any{map[string]any{"screenshotPath": "https://img/d.png"}}},
			map[string]any{"languagecode": "FRA", "appTitle": "Vieux", "description": "vieux"}},
		"binaryList": []any{map[string]any{"binarySeq": "1", "versionCode": "5"}}}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.url = srv.URL
	c := newClient()
	c.api = srv.URL
	return f, c
}

func text(s string) types.String { return types.StringValue(s) }

func TestPageUpdateKeepsWhatItDoesNotManage(t *testing.T) {
	f, c := setup(t)
	icon := filepath.Join(t.TempDir(), "icon.png")
	os.WriteFile(icon, []byte("png"), 0o600)
	sum := sha256.Sum256([]byte("png"))
	m := &appModel{ContentID: text("123"), Title: text("Example App"), ShortDescription: text("Voxels"), Description: text("Long"),
		Icon: text(icon), IconSHA256: text(hex.EncodeToString(sum[:])),
		Translations: map[string]translation{"DEU": {text("Example App"), text("Lang")}, "JPN": {text("Example App"), text("長い")}}}
	if err := c.write(context.Background(), m, nil); err != nil {
		t.Fatal(err)
	}
	u := f.update
	if u["appTitle"] != "Example App" || u["publicationType"] != "03" || u["ageLimit"] != "0" || u["iconKey"] != "key-icon.png" {
		t.Errorf("%v", u)
	}
	if u["sellCountryList"] == nil || len(u["screenshots"].([]any)) != 1 {
		t.Errorf("countries or screenshots lost: %v", u)
	}
	added := u["addLanguage"].([]any)
	if len(added) != 2 {
		t.Fatalf("French was to go, Japanese to come: %v", added)
	}
	de := added[0].(map[string]any)
	if de["languagecode"] != "DEU" || de["description"] != "Lang" || de["newFeature"] != "neu" || len(de["screenshots"].([]any)) != 1 {
		t.Errorf("%v", de)
	}
	if err := c.write(context.Background(), m, m); err != nil || len(f.uploads) != 1 {
		t.Error("an unchanged icon was uploaded again", f.uploads, err)
	}
}

func TestUploadAndSubmit(t *testing.T) {
	f, c := setup(t)
	name := filepath.Join(t.TempDir(), "a.apk")
	out, _ := os.Create(name)
	z := zip.NewWriter(out)
	z.Create("AndroidManifest.xml")
	z.Close()
	out.Close()
	b, _ := os.ReadFile(name)
	sum := sha256.Sum256(b)
	hash := hex.EncodeToString(sum[:])
	ctx, quiet := context.Background(), func(string) {}
	if err := c.send(ctx, "123", 5); err == nil || f.submitted != 0 {
		t.Fatal("submitted with no update open")
	}
	if err := c.putBinary(ctx, "123", name, strings.Repeat("0", 64), 7, false, nil, quiet); err == nil || len(f.uploads) != 0 {
		t.Fatal("a wrong hash was uploaded")
	}
	f.nextCode = "7"
	notes := map[string]string{"ENG": "News", "DEU": "Neues"}
	if err := c.putBinary(ctx, "123", name, hash, 7, false, notes, quiet); err != nil {
		t.Fatal(err)
	}
	if f.uploads[0] != fmt.Sprint("a.apk:", len(b)) || f.update["newFeature"] != "News" || f.update["appTitle"] != "Old" {
		t.Errorf("%v %v", f.uploads, f.update)
	}
	if d := f.update["addLanguage"].([]any)[0].(map[string]any); d["newFeature"] != "Neues" || d["description"] != "alt" {
		t.Errorf("%v", d)
	}
	if err := c.send(ctx, "123", 8); err == nil || f.submitted != 0 {
		t.Fatal("another version was submitted")
	}
	if err := c.send(ctx, "123", 7); err != nil || f.submitted != 1 {
		t.Fatal(err)
	}
}

func TestFailuresInsideHTTP200(t *testing.T) {
	for _, r := range []string{`{"resultCode":"3201","resultMessage":"x"}`, `{"errorCode":"7001","errorMsg":"x"}`} {
		m := map[string]any{}
		json.Unmarshal([]byte(r), &m)
		if failure(m) == "" {
			t.Error(r)
		}
	}
	if failure(map[string]any{"errorCode": nil, "errorMsg": nil}) != "" {
		t.Error("a success reads as a failure")
	}
}

func TestSchemasAreValid(t *testing.T) {
	ctx := context.Background()
	p := New("test")()
	for _, f := range p.Resources(ctx) {
		var s resource.SchemaResponse
		f().Schema(ctx, resource.SchemaRequest{}, &s)
		if d := s.Schema.ValidateImplementation(ctx); d.HasError() {
			t.Error(d)
		}
	}
	for _, f := range p.(provider.ProviderWithActions).Actions(ctx) {
		var s action.SchemaResponse
		f().Schema(ctx, action.SchemaRequest{}, &s)
		if d := s.Schema.ValidateImplementation(ctx); d.HasError() {
			t.Error(d)
		}
	}
}

// TestServe runs the fake on FAKE_ADDR, with a key made at FAKE_KEY, for a run of terraform itself against a test
// build (README.md).
func TestServe(t *testing.T) {
	addr := os.Getenv("FAKE_ADDR")
	if addr == "" {
		t.Skip("FAKE_ADDR is not set")
	}
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	der := x509.MarshalPKCS1PrivateKey(key)
	os.WriteFile(os.Getenv("FAKE_KEY"), pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der}), 0o600)
	t.Fatal(http.ListenAndServe(addr, &fake{key: &key.PublicKey, url: "http://" + addr, nextCode: "7",
		info: map[string]any{"contentStatus": "FOR_SALE", "defaultLanguageCode": "ENG", "paid": "N",
			"binaryList": []any{map[string]any{"binarySeq": "1", "versionCode": "5"}}}}))
}
