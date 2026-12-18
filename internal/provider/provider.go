// Package provider is the galaxystore Terraform provider for the Samsung Galaxy Store Developer API's Content
// Publish part: the store page of an app that already exists in Seller Portal, and two explicit actions, one that puts
// a signed APK into the app's open update and one that submits the update for review. The API registers no new apps.
package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/action"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

var _ provider.ProviderWithActions = (*galaxyProvider)(nil)

type galaxyProvider struct {
	version string
	client  *client
}

// New returns the provider factory for providerserver.Serve.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &galaxyProvider{version: version, client: newClient()} }
}

func (p *galaxyProvider) Metadata(_ context.Context, _ provider.MetadataRequest, r *provider.MetadataResponse) {
	r.TypeName = "galaxystore"
	r.Version = p.version
}

func (*galaxyProvider) Schema(_ context.Context, _ provider.SchemaRequest, r *provider.SchemaResponse) {
	r.Schema = schema.Schema{Description: "Samsung Galaxy Store pages and releases through the Content Publish API. The " +
		"service account is read only from GALAXY_SERVICE_ACCOUNT_ID and the key file GALAXY_PRIVATE_KEY_FILE names."}
}

func (p *galaxyProvider) Configure(_ context.Context, _ provider.ConfigureRequest, r *provider.ConfigureResponse) {
	r.ResourceData = p.client
	r.ActionData = p.client
}

func (*galaxyProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{func() resource.Resource { return &app{} }}
}

func (*galaxyProvider) DataSources(context.Context) []func() datasource.DataSource { return nil }

func (*galaxyProvider) Actions(context.Context) []func() action.Action {
	return []func() action.Action{
		func() action.Action { return &uploadBinary{} },
		func() action.Action { return &submit{} },
	}
}
