package main

import (
	"context"
	"log"

	"terraform-provider-galaxystore/internal/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
)

var version = "dev"

func main() {
	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.terraform.io/local/galaxystore",
	})
	if err != nil {
		log.Fatal(err)
	}
}
