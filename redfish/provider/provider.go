/*
Copyright (c) 2023-2026 Dell Inc. or its subsidiaries. All Rights Reserved.

Licensed under the Mozilla Public License Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://mozilla.org/MPL/2.0/


Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package provider

import (
	"context"
	"crypto/tls"
	"net/http"
	"terraform-provider-redfish/mutexkv"
	"terraform-provider-redfish/redfish/models"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

const (
	fieldNameUser = "user"
	fieldNamePass = "password"
)

// This is a global MutexKV for use within this plugin
var redfishMutexKV = mutexkv.NewMutexKV()

// Ensure the implementation satisfies the provider.Provider interface.
var _ provider.Provider = &redfishProvider{}

// New - returns new provider struct definition.
func New() provider.Provider {
	return &redfishProvider{}
}

type redfishProvider struct {
	models.ProviderConfig
	RetryConfig   RetryConfig
	HTTPTransport http.RoundTripper
}

// Metadata - provider metadata AKA name.
func (*redfishProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "redfish_"
}

// Schema implements provider.Provider.
func (*redfishProvider) Schema(ctx context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Terraform Provider Redfish",
		Attributes: map[string]schema.Attribute{
			fieldNameUser: schema.StringAttribute{
				MarkdownDescription: "This field is the user to login against the redfish API",
				Description:         "This field is the user to login against the redfish API",
				Optional:            true,
			},
			fieldNamePass: schema.StringAttribute{
				MarkdownDescription: "This field is the password related to the user given",
				Description:         "This field is the password related to the user given",
				Optional:            true,
				Sensitive:           true,
			},
			"redfish_servers": schema.MapNestedAttribute{
				MarkdownDescription: "Map of server BMCs with their alias keys and respective user credentials. " +
					"This is required when resource/datasource's `redfish_alias` is not null",
				Description: "Map of server BMCs with their alias keys and respective user credentials. " +
					"This is required when resource/datasource's `redfish_alias` is not null",
				Optional: true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						fieldNameUser: schema.StringAttribute{
							Optional:    true,
							Description: "User name for login",
						},
						fieldNamePass: schema.StringAttribute{
							Optional:    true,
							Description: "User password for login",
							Sensitive:   true,
						},
						"endpoint": schema.StringAttribute{
							Required:    true,
							Description: "Server BMC IP address or hostname",
						},
						"ssl_insecure": schema.BoolAttribute{
							Optional:    true,
							Description: "This field indicates whether the SSL/TLS certificate must be verified or not",
						},
					},
				},
				Validators: []validator.Map{
					mapvalidator.KeysAre(stringvalidator.LengthAtLeast(1)),
				},
			},
		},
	}
	tflog.Trace(ctx, "resource schema created")
}

// Configure - provider pre-initiate calle function.
func (p *redfishProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	// If the upstream provider SDK or HTTP client requires configuration, such
	// as authentication or logging, this is a great opportunity to do so.
	tflog.Trace(ctx, "Started configuring the provider")
	config := models.ProviderConfig{}
	diags := req.Config.Get(ctx, &config)
	resp.Diagnostics.Append(diags...)

	if config.Username.IsUnknown() {
		// Cannot connect to client with an unknown value
		resp.Diagnostics.AddWarning(
			"Unable to create client",
			"Cannot use unknown value as username",
		)
		return
	}

	if config.Password.IsUnknown() {
		// Cannot connect to client with an unknown value
		resp.Diagnostics.AddWarning(
			"Unable to create client",
			"Cannot use unknown value as password",
		)
		return
	}

	p.Username = config.Username
	p.Password = config.Password
	p.Servers = config.Servers

	// Initialize retry configuration with default values
	p.RetryConfig = DefaultRetryConfig()
	tflog.Info(ctx, "Retry logic enabled", map[string]any{
		"max_retries":     p.RetryConfig.MaxRetries,
		"retry_interval":  p.RetryConfig.RetryInterval.String(),
		"retryable_codes": p.RetryConfig.RetryableStatusCodes,
	})

	// Create base HTTP transport with secure TLS configuration by default
	// Individual resources/data sources can create per-connection transports
	// with custom TLS settings via GetHTTPClientWithTLS()
	baseTransport := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}

	// Wrap with retry transport
	p.HTTPTransport = NewRetryableTransport(baseTransport, p.RetryConfig)
	tflog.Info(ctx, "HTTP transport configured with retry logic")

	resp.ResourceData = p
	resp.DataSourceData = p

	tflog.Trace(ctx, "Finished configuring the provider")
}

// Resources function to add new resource
func (*redfishProvider) Resources(_ context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		NewPowerResource,
		NewVirtualMediaResource,
		NewUserAccountResource,
		NewSimpleUpdateResource,
		NewDellIdracAttributesResource,
		NewRedfishStorageVolumeResource,
		NewBiosResource,
		NewManagerResetResource,
		NewBootOrderResource,
		NewBootSourceOverrideResource,
		NewCertificateResource,
		NewDellLCAttributesResource,
		NewDellSystemAttributesResource,
		NewIdracFirmwareUpdateResource,
		NewUserAccountPasswordResource,
		NewScpImportResource,
		NewScpExportResource,
		NewRedfishNICResource,
		NewRedfishStorageControllerResource,
		NewRedfishDirectoryServiceAuthProviderResource,
		NewRedfishDirectoryServiceAuthProviderCertificateResource,
	}
}

// DataSources function to add new data-source
func (*redfishProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewBiosDatasource,
		NewDellIdracAttributesDatasource,
		NewStorageDatasource,
		NewDellVirtualMediaDatasource,
		NewSystemBootDatasource,
		NewFirmwareInventoryDatasource,
		NewNICDatasource,
		NewStorageControllerDatasource,
		NewDirectoryServiceAuthProviderDatasource,
		NewDirectoryServiceAuthProviderCertificateDatasource,
	}
}

// GetHTTPClient returns an HTTP client configured with retry logic
// This method should be used by resources and data sources when creating gofish clients
func (p *redfishProvider) GetHTTPClient() *http.Client {
	return &http.Client{
		Transport: p.HTTPTransport,
		Timeout:   p.RetryConfig.TotalTimeout() + time.Minute,
	}
}

// GetHTTPClientWithTLS returns an HTTP client configured with retry logic and custom TLS settings
// This method should be used by resources and data sources when creating gofish clients
// that require per-connection TLS configuration based on ssl_insecure setting
func (p *redfishProvider) GetHTTPClientWithTLS(sslInsecure bool) *http.Client {
	// Wrap with retry transport
	retryTransport := NewRetryableTransport(newTLSTransport(sslInsecure), p.RetryConfig)

	return &http.Client{
		Transport: retryTransport,
		Timeout:   p.RetryConfig.TotalTimeout() + time.Minute,
	}
}

// GetHTTPClientWithTLSNoRetry returns an HTTP client with the ssl_insecure TLS settings but without retry logic,
// for callers that poll on their own schedule and must not block for RetryConfig.RetryInterval
func (*redfishProvider) GetHTTPClientWithTLSNoRetry(sslInsecure bool, timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: newTLSTransport(sslInsecure),
		Timeout:   timeout,
	}
}

// newTLSTransport creates a base transport with TLS configuration based on ssl_insecure parameter
func newTLSTransport(sslInsecure bool) *http.Transport {
	return &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			// #nosec G402 - InsecureSkipVerify is configurable via ssl_insecure parameter for user flexibility
			InsecureSkipVerify: sslInsecure,
		},
	}
}

func (*redfishProvider) getProviderServersModelType() map[string]attr.Type {
	return map[string]attr.Type{
		fieldNameUser:  types.StringType,
		fieldNamePass:  types.StringType,
		"endpoint":     types.StringType,
		"ssl_insecure": types.BoolType,
	}
}

func (p *redfishProvider) updateProviderServersByAlias(ctx context.Context, alias, newUser, newPassword string) (diags diag.Diagnostics) {
	// do nothing if alias is empty, or user/password not changed
	if newUser == "" && newPassword == "" || alias == "" {
		return
	}

	attributes := make(map[string]attr.Value)
	serversMap := make(map[string]models.RedfishServerPure)
	if diags = p.Servers.ElementsAs(ctx, &serversMap, true); diags.HasError() {
		return
	}
	for key, value := range serversMap {
		serverItemMap := map[string]attr.Value{
			fieldNameUser:  types.StringValue(value.User.ValueString()),
			fieldNamePass:  types.StringValue(value.Password.ValueString()),
			"endpoint":     types.StringValue(value.Endpoint.ValueString()),
			"ssl_insecure": types.BoolValue(value.SslInsecure.ValueBool()),
		}
		if alias == key {
			if newPassword != "" {
				serverItemMap[fieldNamePass] = types.StringValue(newPassword)
			}
			if newUser != "" {
				serverItemMap[fieldNameUser] = types.StringValue(newUser)
			}
		}
		newValue, diags := types.ObjectValue(p.getProviderServersModelType(), serverItemMap)
		if diags.HasError() {
			return diags
		}
		attributes[key] = newValue
	}

	newServerMap, diags := types.MapValue(types.ObjectType{AttrTypes: p.getProviderServersModelType()}, attributes)
	if diags.HasError() {
		return diags
	}
	p.Servers = newServerMap
	return
}
