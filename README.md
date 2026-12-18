# Samsung Galaxy Store Terraform provider

Manage store metadata with `galaxystore_app`. Use `galaxystore_upload_apk` and `galaxystore_submit` as explicit release actions. The provider uses the Samsung Content Publish API.

## Local development

Use Terraform 1.14 or later and the Go version specified in go.mod.

```sh
go test ./...
go vet ./...
go build -trimpath -o bin/terraform-provider-galaxystore .
```

Configure a local Terraform development override for `registry.terraform.io/local/galaxystore` pointing to the build directory. Use `local/galaxystore` as the required provider source. This is a local build, not a published Registry package.

Set GALAXY_SERVICE_ACCOUNT_ID and GALAXY_PRIVATE_KEY_FILE (path to a private key) in your environment. Keep credentials and state out of version control. Review the target app and build before invoking a release action. Unit tests use simulated services.
