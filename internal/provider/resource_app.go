package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// languages are the codes of defaultLanguageCode and addLanguage (content-publish-api/reference.html).
var languages = strings.Fields("ARA BUL ZHO 002 HRV CES DAN NLD ENG EST FIN FRA GLA DEU ELL HEB HUN IND ITA JPN KAZ " +
	"KOR LAV LIT NOR FAS POL POR RON RUS SRP SLK SPA SWE THA TUR UKR VIE")

type app struct{ client *client }

var _ resource.ResourceWithImportState = (*app)(nil)
var _ resource.ResourceWithValidateConfig = (*app)(nil)

type translation struct {
	Title       types.String `tfsdk:"title"`
	Description types.String `tfsdk:"description"`
}

type appModel struct {
	ContentID        types.String           `tfsdk:"content_id"`
	Title            types.String           `tfsdk:"title"`
	ShortDescription types.String           `tfsdk:"short_description"`
	Description      types.String           `tfsdk:"description"`
	Translations     map[string]translation `tfsdk:"translations"`
	PrivacyPolicyURL types.String           `tfsdk:"privacy_policy_url"`
	SupportEmail     types.String           `tfsdk:"support_email"`
	SupportURL       types.String           `tfsdk:"support_url"`
	Copyright        types.String           `tfsdk:"copyright_holder"`
	YouTubeURL       types.String           `tfsdk:"youtube_url"`
	OpenSourceURL    types.String           `tfsdk:"open_source_url"`
	PublicationType  types.String           `tfsdk:"publication_type"`
	Icon             types.String           `tfsdk:"icon"`
	IconSHA256       types.String           `tfsdk:"icon_sha256"`
	Hero             types.String           `tfsdk:"hero_image"`
	HeroSHA256       types.String           `tfsdk:"hero_image_sha256"`
	Screenshots      types.List             `tfsdk:"screenshots"`
	ScreenshotSHA256 types.List             `tfsdk:"screenshots_sha256"`
}

// scalars ties the plain text attributes to the API's fields and their limits in bytes.
func (m *appModel) scalars() []struct {
	name, field string
	limit       int
	value       *types.String
} {
	return []struct {
		name, field string
		limit       int
		value       *types.String
	}{
		{"title", "appTitle", 100, &m.Title},
		{"short_description", "shortDescription", 40, &m.ShortDescription},
		{"description", "longDescription", 4000, &m.Description},
		{"privacy_policy_url", "privatePolicyURL", 200, &m.PrivacyPolicyURL},
		{"support_email", "supportEMail", 100, &m.SupportEmail},
		{"support_url", "supportedSiteUrl", 200, &m.SupportURL},
		{"copyright_holder", "copyrightHolder", 100, &m.Copyright},
		{"youtube_url", "youTubeURL", 0, &m.YouTubeURL},
		{"open_source_url", "openSourceURL", 200, &m.OpenSourceURL},
		{"publication_type", "publicationType", 0, &m.PublicationType},
	}
}

func (*app) Metadata(_ context.Context, r resource.MetadataRequest, s *resource.MetadataResponse) {
	s.TypeName = r.ProviderTypeName + "_app"
}

func (*app) Schema(_ context.Context, _ resource.SchemaRequest, s *resource.SchemaResponse) {
	optional := func(text string) schema.StringAttribute {
		return schema.StringAttribute{Optional: true, Description: text}
	}
	s.Schema = schema.Schema{
		Description: "An app's store page. The app must exist in Seller Portal. A change opens an update of the app " +
			"(state Registering), which reaches the store only when it is submitted. Prices, countries, age limit and " +
			"category stay as Seller Portal has them. Destroying the resource only drops it from the state.",
		Attributes: map[string]schema.Attribute{
			"content_id": schema.StringAttribute{Required: true, Description: "The 12-digit content ID",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"title":             schema.StringAttribute{Required: true, Description: "In the default language, up to 100 bytes"},
			"short_description": schema.StringAttribute{Required: true, Description: "Up to 40 bytes; the store has it only in the default language"},
			"description":       schema.StringAttribute{Required: true, Description: "Up to 4,000 bytes"},
			"translations": schema.MapNestedAttribute{Optional: true,
				Description: "Every other language of the page by Samsung's code (DEU, 002 for Traditional Chinese, ...); a language not listed is removed",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"title":       schema.StringAttribute{Required: true},
					"description": schema.StringAttribute{Required: true},
				}}},
			"privacy_policy_url": optional("Up to 200 bytes"),
			"support_email":      optional("Up to 100 bytes"),
			"support_url":        optional("Up to 200 bytes"),
			"copyright_holder":   optional("Up to 100 bytes"),
			"youtube_url":        optional("The page's video"),
			"open_source_url":    optional("Up to 200 bytes"),
			"publication_type":   optional("01: for sale as soon as the review passes, 02: on a date, 03: by hand"),
			"icon":               optional("PNG, 512x512, up to 1 MB"),
			"icon_sha256":        optional("filesha256() of icon"),
			"hero_image":         optional("JPEG or PNG, 1200x675, up to 1 MB (games)"),
			"hero_image_sha256":  optional("filesha256() of hero_image"),
			"screenshots": schema.ListAttribute{Optional: true, ElementType: types.StringType,
				Description: "4 to 8 JPEG or PNG files in order, 320 to 3840 px, at most 2:1"},
			"screenshots_sha256": schema.ListAttribute{Optional: true, ElementType: types.StringType,
				Description: "filesha256() of each screenshot"},
		},
	}
}

func (a *app) Configure(_ context.Context, r resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if c, ok := r.ProviderData.(*client); ok {
		a.client = c
	}
}

func (*app) ValidateConfig(ctx context.Context, r resource.ValidateConfigRequest, s *resource.ValidateConfigResponse) {
	// Unknown translations cannot be read into the model; the check then runs at plan time, when they are known.
	var raw types.Map
	s.Diagnostics.Append(r.Config.GetAttribute(ctx, path.Root("translations"), &raw)...)
	if s.Diagnostics.HasError() || raw.IsUnknown() {
		return
	}
	var m appModel
	s.Diagnostics.Append(r.Config.Get(ctx, &m)...)
	if s.Diagnostics.HasError() {
		return
	}
	long := func(p path.Path, v types.String, limit int) {
		if n := len(v.ValueString()); limit > 0 && n > limit {
			s.Diagnostics.AddAttributeError(p, "Too long", fmt.Sprintf("%d bytes; the Galaxy Store takes %d.", n, limit))
		}
	}
	for _, f := range m.scalars() {
		long(path.Root(f.name), *f.value, f.limit)
	}
	for code, t := range m.Translations {
		p := path.Root("translations").AtMapKey(code)
		if !slices.Contains(languages, code) {
			s.Diagnostics.AddAttributeError(p, "Unsupported language", code+" is not a language code of the Galaxy Store.")
		}
		long(p.AtName("title"), t.Title, 100)
		long(p.AtName("description"), t.Description, 4000)
	}
	files, hashes := m.Screenshots, m.ScreenshotSHA256
	if files.IsUnknown() || hashes.IsUnknown() || files.IsNull() && hashes.IsNull() {
		return
	}
	if n := len(files.Elements()); n < 4 || n > 8 {
		s.Diagnostics.AddAttributeError(path.Root("screenshots"), "Wrong number", "The Galaxy Store takes 4 to 8 screenshots.")
	}
	if len(files.Elements()) != len(hashes.Elements()) {
		s.Diagnostics.AddAttributeError(path.Root("screenshots_sha256"), "One hash per file", "screenshots and screenshots_sha256 differ in length.")
	}
}

func (c *client) uploadImage(ctx context.Context, file, hash string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != hash {
		return "", fmt.Errorf("%s changed after the plan", file)
	}
	return c.upload(ctx, file, bytes.NewReader(b), int64(len(b)))
}

// write sends the page as one contentUpdate. old is the state before, nil on create; only images whose hash changed
// are uploaded.
func (c *client) write(ctx context.Context, m, old *appModel) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	content := m.ContentID.ValueString()
	info, err := c.info(ctx, content)
	if err != nil {
		return err
	}
	if old == nil {
		old = &appModel{}
	}
	u := base(content, info)
	for _, f := range m.scalars() {
		if !f.value.IsNull() {
			u[f.field] = f.value.ValueString()
		}
	}
	if !m.PrivacyPolicyURL.IsNull() {
		u["privatePolicyURLYN"] = "Y"
	}

	before := map[string]map[string]any{}
	if list, ok := u["addLanguage"].([]any); ok {
		for _, v := range list {
			l := v.(map[string]any)
			before[fmt.Sprint(l["languagecode"])] = l
		}
	}
	added := []any{}
	for _, code := range languages {
		t, ok := m.Translations[code]
		if !ok {
			continue
		}
		l := before[code]
		if l == nil {
			l = map[string]any{"languagecode": code}
		}
		l["appTitle"], l["description"] = t.Title.ValueString(), t.Description.ValueString()
		added = append(added, l)
	}
	u["addLanguage"] = added

	for _, image := range []struct {
		field           string
		file, hash, was types.String
	}{{"iconKey", m.Icon, m.IconSHA256, old.IconSHA256}, {"heroImageKey", m.Hero, m.HeroSHA256, old.HeroSHA256}} {
		if image.file.IsNull() || image.hash.Equal(image.was) {
			continue
		}
		if u[image.field], err = c.uploadImage(ctx, image.file.ValueString(), image.hash.ValueString()); err != nil {
			return err
		}
	}
	if !m.Screenshots.IsNull() && !m.ScreenshotSHA256.Equal(old.ScreenshotSHA256) {
		var files, hashes []string
		m.Screenshots.ElementsAs(ctx, &files, false)
		m.ScreenshotSHA256.ElementsAs(ctx, &hashes, false)
		shots := []any{}
		for n, f := range files {
			key, err := c.uploadImage(ctx, f, hashes[n])
			if err != nil {
				return err
			}
			shots = append(shots, map[string]any{"screenshotPath": nil, "screenshotKey": key, "reuseYn": false})
		}
		u["screenshots"] = shots
	}
	_, err = c.post(ctx, "/seller/contentUpdate", u)
	return err
}

func (a *app) Create(ctx context.Context, r resource.CreateRequest, s *resource.CreateResponse) {
	var m appModel
	s.Diagnostics.Append(r.Plan.Get(ctx, &m)...)
	if s.Diagnostics.HasError() {
		return
	}
	if err := a.client.write(ctx, &m, nil); err != nil {
		s.Diagnostics.AddError("Galaxy Store page not written", err.Error())
		return
	}
	s.Diagnostics.Append(s.State.Set(ctx, &m)...)
}

func (a *app) Update(ctx context.Context, r resource.UpdateRequest, s *resource.UpdateResponse) {
	var m, old appModel
	s.Diagnostics.Append(r.Plan.Get(ctx, &m)...)
	s.Diagnostics.Append(r.State.Get(ctx, &old)...)
	if s.Diagnostics.HasError() {
		return
	}
	if err := a.client.write(ctx, &m, &old); err != nil {
		s.Diagnostics.AddError("Galaxy Store page not written", err.Error())
		return
	}
	s.Diagnostics.Append(s.State.Set(ctx, &m)...)
}

func sameText(a, b string) bool {
	f := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }
	return f(a) == f(b)
}

func refreshed(state types.String, live any) types.String {
	text, _ := live.(string)
	if !state.IsNull() && sameText(state.ValueString(), text) {
		return state
	}
	return types.StringValue(text)
}

func (a *app) Read(ctx context.Context, r resource.ReadRequest, s *resource.ReadResponse) {
	var m appModel
	s.Diagnostics.Append(r.State.Get(ctx, &m)...)
	if s.Diagnostics.HasError() {
		return
	}
	a.client.mu.Lock()
	info, err := a.client.info(ctx, m.ContentID.ValueString())
	a.client.mu.Unlock()
	if err != nil {
		s.Diagnostics.AddError("Galaxy Store page not read", err.Error())
		return
	}
	imported := m.Title.IsNull()
	for _, f := range m.scalars() {
		if !f.value.IsNull() || imported && info[f.field] != nil && info[f.field] != "" {
			*f.value = refreshed(*f.value, info[f.field])
		}
	}
	live := map[string]translation{}
	list, _ := info["addLanguage"].([]any)
	for _, v := range list {
		if l, ok := v.(map[string]any); ok {
			code := fmt.Sprint(l["languagecode"])
			was := m.Translations[code]
			live[code] = translation{refreshed(was.Title, l["appTitle"]), refreshed(was.Description, l["description"])}
		}
	}
	if len(live) > 0 || m.Translations != nil {
		m.Translations = live
	}
	// The images come back as URLs, not hashes: another number of screenshots means they were changed by hand.
	if shots, _ := info["screenshots"].([]any); !m.ScreenshotSHA256.IsNull() && len(shots) != len(m.ScreenshotSHA256.Elements()) {
		m.ScreenshotSHA256, _ = types.ListValueFrom(ctx, types.StringType, []string{})
	}
	s.Diagnostics.Append(s.State.Set(ctx, &m)...)
}

func (*app) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {}

func (*app) ImportState(ctx context.Context, r resource.ImportStateRequest, s *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("content_id"), r, s)
}
