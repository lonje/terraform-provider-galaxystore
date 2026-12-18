package provider

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type uploadBinary struct{ client *client }

type uploadInput struct {
	ContentID    types.String `tfsdk:"content_id"`
	APK          types.String `tfsdk:"apk"`
	SHA256       types.String `tfsdk:"sha256"`
	VersionCode  types.Int64  `tfsdk:"version_code"`
	GMS          types.Bool   `tfsdk:"google_mobile_services"`
	ReleaseNotes types.Map    `tfsdk:"release_notes"`
}

func (*uploadBinary) Metadata(_ context.Context, r action.MetadataRequest, s *action.MetadataResponse) {
	s.TypeName = r.ProviderTypeName + "_upload_apk"
}

func (*uploadBinary) Schema(_ context.Context, _ action.SchemaRequest, s *action.SchemaResponse) {
	s.Schema = schema.Schema{
		Description: "Put one signed APK into the app's open update (opened when there is none) with the device settings of " +
			"the current binary, remove the older binaries from the update and set the release notes. The update stays in " +
			"Seller Portal's Registering state: galaxystore_submit sends it for review.",
		Attributes: map[string]schema.Attribute{
			"content_id":             schema.StringAttribute{Required: true},
			"apk":                    schema.StringAttribute{Required: true, Description: "Absolute path of the signed .apk"},
			"sha256":                 schema.StringAttribute{Required: true, Description: "Lowercase SHA-256 of the .apk"},
			"version_code":           schema.Int64Attribute{Required: true, Description: "The APK's versionCode, checked against Samsung's reading"},
			"google_mobile_services": schema.BoolAttribute{Required: true, Description: "Whether the app uses Google Mobile Services"},
			"release_notes": schema.MapAttribute{Required: true, ElementType: types.StringType,
				Description: "New features by language code (ENG, DEU, ...), up to 4,000 bytes each"},
		},
	}
}

func (a *uploadBinary) Configure(_ context.Context, r action.ConfigureRequest, _ *action.ConfigureResponse) {
	if c, ok := r.ProviderData.(*client); ok {
		a.client = c
	}
}

func checkAPK(name, hash string) (*os.File, int64, error) {
	if !filepath.IsAbs(name) || !strings.HasSuffix(name, ".apk") {
		return nil, 0, fmt.Errorf("%s: give an absolute path of an .apk", name)
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, 0, err
	}
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err == nil && hex.EncodeToString(h.Sum(nil)) != hash {
		err = fmt.Errorf("%s: the SHA-256 is %x, not the one given", name, h.Sum(nil))
	}
	if err == nil {
		var z *zip.Reader
		if z, err = zip.NewReader(f, size); err == nil {
			if _, e := z.Open("AndroidManifest.xml"); e != nil {
				err = fmt.Errorf("%s: no AndroidManifest.xml inside: not an APK", name)
			}
		}
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, size, nil
}

// binaries returns the update's binaries as sequence number and versionCode, both as text.
func binaries(info map[string]any) (seqs, codes []string) {
	list, _ := info["binaryList"].([]any)
	for _, v := range list {
		if b, ok := v.(map[string]any); ok && b["binarySeq"] != nil {
			seqs, codes = append(seqs, fmt.Sprint(b["binarySeq"])), append(codes, fmt.Sprint(b["versionCode"]))
		}
	}
	return seqs, codes
}

func (c *client) putBinary(ctx context.Context, content, name, hash string, code int64, gms bool, notes map[string]string, progress func(string)) error {
	for language, text := range notes {
		if !slices.Contains(languages, language) || len(text) > 4000 {
			return fmt.Errorf("release_notes: %s is not a language of the store or is over 4,000 bytes", language)
		}
	}
	f, size, err := checkAPK(name, hash)
	if err != nil {
		return err
	}
	defer f.Close()
	c.mu.Lock()
	defer c.mu.Unlock()
	info, err := c.info(ctx, content)
	if err != nil {
		return err
	}
	key, err := c.upload(ctx, name, f, size)
	if err != nil {
		return err
	}
	u := base(content, info)
	if text, ok := notes[fmt.Sprint(info["defaultLanguageCode"])]; ok {
		u["newFeature"] = text
	}
	added, _ := u["addLanguage"].([]any)
	for _, v := range added {
		l := v.(map[string]any)
		if text, ok := notes[fmt.Sprint(l["languagecode"])]; ok {
			l["newFeature"] = text
		}
	}
	if _, err := c.post(ctx, "/seller/contentUpdate", u); err != nil {
		return err
	}
	old, _ := binaries(info)
	binary := map[string]any{"contentId": content, "filekey": key, "gms": map[bool]string{true: "Y", false: "N"}[gms]}
	if len(old) > 0 {
		binary["binarySeqForDeviceInfo"] = old[len(old)-1]
	}
	if _, err := c.post(ctx, "/seller/v2/content/binary", binary); err != nil {
		return err
	}
	for _, seq := range old {
		q := url.Values{"contentId": {content}, "binarySeq": {seq}}
		if _, err := c.do(ctx, http.MethodDelete, "/seller/v2/content/binary?"+q.Encode(), "", nil, 0); err != nil {
			return err
		}
	}
	if info, err = c.info(ctx, content); err != nil {
		return err
	}
	if _, codes := binaries(info); len(codes) != 1 || codes[0] != fmt.Sprint(code) {
		return fmt.Errorf("the update now holds versionCodes %v, not only %d; nothing was submitted", codes, code)
	}
	progress(fmt.Sprintf("The update holds %s, versionCode %d; it waits for galaxystore_submit.", filepath.Base(name), code))
	return nil
}

func (a *uploadBinary) Invoke(ctx context.Context, r action.InvokeRequest, s *action.InvokeResponse) {
	var v uploadInput
	s.Diagnostics.Append(r.Config.Get(ctx, &v)...)
	notes := map[string]string{}
	s.Diagnostics.Append(v.ReleaseNotes.ElementsAs(ctx, &notes, false)...)
	if s.Diagnostics.HasError() {
		return
	}
	progress := func(m string) { s.SendProgress(action.InvokeProgressEvent{Message: m}) }
	if err := a.client.putBinary(ctx, v.ContentID.ValueString(), v.APK.ValueString(), v.SHA256.ValueString(),
		v.VersionCode.ValueInt64(), v.GMS.ValueBool(), notes, progress); err != nil {
		s.Diagnostics.AddError("APK not uploaded to the Galaxy Store", err.Error())
	}
}

type submit struct{ client *client }

type submitInput struct {
	ContentID   types.String `tfsdk:"content_id"`
	VersionCode types.Int64  `tfsdk:"version_code"`
}

func (*submit) Metadata(_ context.Context, r action.MetadataRequest, s *action.MetadataResponse) {
	s.TypeName = r.ProviderTypeName + "_submit"
}

func (*submit) Schema(_ context.Context, _ action.SchemaRequest, s *action.SchemaResponse) {
	s.Schema = schema.Schema{
		Description: "Submit the app's open update (its APK and every page change in it) for Samsung's review. Refuses when " +
			"the app is not in the Registering state or the update holds another versionCode.",
		Attributes: map[string]schema.Attribute{
			"content_id":   schema.StringAttribute{Required: true},
			"version_code": schema.Int64Attribute{Required: true, Description: "The versionCode the update must hold"},
		},
	}
}

func (a *submit) Configure(_ context.Context, r action.ConfigureRequest, _ *action.ConfigureResponse) {
	if c, ok := r.ProviderData.(*client); ok {
		a.client = c
	}
}

func (c *client) send(ctx context.Context, content string, code int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	info, err := c.info(ctx, content)
	if err != nil {
		return err
	}
	status := fmt.Sprint(info["contentStatus"])
	if !slices.Contains([]string{"REGISTERING", "UPDATING", "RE_REGISTERING"}, status) {
		return fmt.Errorf("the app is %s: no update is open", status)
	}
	if _, codes := binaries(info); len(codes) == 0 || slices.ContainsFunc(codes, func(v string) bool { return v != fmt.Sprint(code) }) {
		return fmt.Errorf("the update holds versionCodes %v, not %d", codes, code)
	}
	_, err = c.post(ctx, "/seller/contentSubmit", map[string]any{"contentId": content})
	return err
}

func (a *submit) Invoke(ctx context.Context, r action.InvokeRequest, s *action.InvokeResponse) {
	var v submitInput
	s.Diagnostics.Append(r.Config.Get(ctx, &v)...)
	if s.Diagnostics.HasError() {
		return
	}
	if err := a.client.send(ctx, v.ContentID.ValueString(), v.VersionCode.ValueInt64()); err != nil {
		s.Diagnostics.AddError("Not submitted to the Galaxy Store", err.Error())
		return
	}
	s.SendProgress(action.InvokeProgressEvent{Message: "Submitted for Samsung's review."})
}
