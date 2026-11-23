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

// Package provider implements Terraform Redfish provider resources and datasources.
package provider

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"terraform-provider-redfish/gofish/dell"
	"terraform-provider-redfish/redfish/models"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	datasourceSchema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	resourceSchema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/stmcginnis/gofish"
	"github.com/stmcginnis/gofish/redfish"
)

// this defines the operation being executed on resource via terraform
type operation uint8

const (
	operationRead operation = iota + 1
	operationCreate
	operationUpdate
	operationDelete
	operationImport
	redfishServerMD       = "List of server BMCs and their respective user credentials"
	redfishAliasMD        = "Alias name for server BMCs. The key in provider's `redfish_servers` map"
	endpointFieldName     = "endpoint"
	redfishAliasFieldName = "redfish_alias"
)

// ServerStatusChecker has required fields for Check() method
type ServerStatusChecker struct {
	Service  *gofish.Service
	Endpoint string
	Interval int
	Timeout  int
	Connect  func() (*gofish.APIClient, error)
}

var serverStatusInitialDelay = 30 * time.Second

const statusProbeRequestTimeout = 30 * time.Second

// RedfishServerSchema to construct schema of redfish server
func RedfishServerSchema() map[string]resourceSchema.Attribute {
	return map[string]resourceSchema.Attribute{
		"user": resourceSchema.StringAttribute{
			Optional:    true,
			Description: "User name for login",
		},
		"password": resourceSchema.StringAttribute{
			Optional:    true,
			Description: "User password for login",
			Sensitive:   true,
		},
		endpointFieldName: resourceSchema.StringAttribute{
			Optional:    true,
			Description: "Server BMC IP address or hostname",
			Validators: []validator.String{
				stringvalidator.AtLeastOneOf(
					path.MatchRelative().AtParent().AtName(redfishAliasFieldName),
					path.MatchRelative().AtParent().AtName(endpointFieldName),
				),
			},
		},
		"ssl_insecure": resourceSchema.BoolAttribute{
			Optional:    true,
			Description: "This field indicates whether the SSL/TLS certificate must be verified or not",
		},
		redfishAliasFieldName: resourceSchema.StringAttribute{
			MarkdownDescription: redfishAliasMD,
			Description:         redfishAliasMD,
			Optional:            true,
			Validators: []validator.String{
				stringvalidator.AtLeastOneOf(
					path.MatchRelative().AtParent().AtName(redfishAliasFieldName),
					path.MatchRelative().AtParent().AtName(endpointFieldName),
				),
			},
		},
	}
}

// RedfishServerDatasourceSchema to construct schema of redfish server
func RedfishServerDatasourceSchema() map[string]datasourceSchema.Attribute {
	return map[string]datasourceSchema.Attribute{
		"user": datasourceSchema.StringAttribute{
			Optional:    true,
			Description: "User name for login",
		},
		"password": datasourceSchema.StringAttribute{
			Optional:    true,
			Description: "User password for login",
			Sensitive:   true,
		},
		endpointFieldName: datasourceSchema.StringAttribute{
			Optional:    true,
			Description: "Server BMC IP address or hostname",
			Validators: []validator.String{
				stringvalidator.AtLeastOneOf(
					path.MatchRelative().AtParent().AtName(redfishAliasFieldName),
					path.MatchRelative().AtParent().AtName(endpointFieldName),
				),
			},
		},
		"ssl_insecure": datasourceSchema.BoolAttribute{
			Optional:    true,
			Description: "This field indicates whether the SSL/TLS certificate must be verified or not",
		},
		redfishAliasFieldName: datasourceSchema.StringAttribute{
			MarkdownDescription: redfishAliasMD,
			Description:         redfishAliasMD,
			Optional:            true,
			Validators: []validator.String{
				stringvalidator.AtLeastOneOf(
					path.MatchRelative().AtParent().AtName(redfishAliasFieldName),
					path.MatchRelative().AtParent().AtName(endpointFieldName),
				),
			},
		},
	}
}

// RedfishServerResourceBlockMap to construct common block map for data sources
func RedfishServerResourceBlockMap() map[string]resourceSchema.Block {
	return map[string]resourceSchema.Block{
		"redfish_server": resourceSchema.ListNestedBlock{
			MarkdownDescription: redfishServerMD,
			Description:         redfishServerMD,
			Validators: []validator.List{
				listvalidator.SizeAtMost(1),
				listvalidator.IsRequired(),
			},
			NestedObject: resourceSchema.NestedBlockObject{
				Attributes: RedfishServerSchema(),
			},
		},
	}
}

// RedfishServerDatasourceBlockMap to construct common block map for data sources
func RedfishServerDatasourceBlockMap() map[string]datasourceSchema.Block {
	return map[string]datasourceSchema.Block{
		"redfish_server": datasourceSchema.ListNestedBlock{
			MarkdownDescription: redfishServerMD,
			Description:         redfishServerMD,
			Validators: []validator.List{
				listvalidator.SizeAtMost(1),
				listvalidator.IsRequired(),
			},
			NestedObject: datasourceSchema.NestedBlockObject{
				Attributes: RedfishServerDatasourceSchema(),
			},
		},
	}
}

// getSystemResourceWithService retrieves a concrete ComputerSystem resource for a given Service instance,
// optionally filtering the systems using the given sysid.
//
// The function takes the following arguments:
// - service: a pointer to a Service instance.
// - sysid: an optional string representing the system ID to filter the systems.
//
// The function returns a pointer to a ComputerSystem instance and an error, if any.
// Based on an instance of Service from the gofish library, retrieve a concrete ComputerSystem on which we can take action.
// If sysid is not empty, filter the systems using sysid.
func getSystemResource(service *gofish.Service, sysid string) (*redfish.ComputerSystem, error) {
	if service == nil {
		return nil, fmt.Errorf("gofish.Service is nil")
	}

	systems, err := service.Systems()
	if err != nil {
		return nil, err
	}

	if len(systems) == 0 {
		return nil, errors.New("no computer systems found")
	}

	if len(sysid) == 0 {
		// Use the first system if sysid is not provided
		return systems[0], nil
	}

	for _, system := range systems {
		if system.ID == sysid {
			return system, nil
		}
	}

	return nil, errors.New("no computer system found with given system id")
}

// NewConfig function creates the needed gofish structs to query the redfish API
// See https://github.com/stmcginnis/gofish for details. This function returns a Service struct which can then be
// used to make any required API calls.
// To-Do: Verify from plan modifier, if required implement wrapper for validation of unknown in redfish_server.
func NewConfig(pconfig *redfishProvider, rserver *[]models.RedfishServer) (*gofish.APIClient, error) {
	return connectWithHTTPClient(pconfig, rserver, pconfig.GetHTTPClientWithTLS) // Use retry-enabled HTTP client with TLS config
}

// NewStatusProbeConfig is NewConfig without the retry transport, for ServerStatusChecker probes that run while the
// iDRAC webservices restart: a dropped connection fails fast and is re-polled at the checker interval.
func NewStatusProbeConfig(pconfig *redfishProvider, rserver *[]models.RedfishServer) (*gofish.APIClient, error) {
	return connectWithHTTPClient(pconfig, rserver, func(sslInsecure bool) *http.Client {
		return pconfig.GetHTTPClientWithTLSNoRetry(sslInsecure, statusProbeRequestTimeout)
	})
}

func connectWithHTTPClient(
	pconfig *redfishProvider, rserver *[]models.RedfishServer, httpClient func(sslInsecure bool) *http.Client,
) (*gofish.APIClient, error) {
	if len(*rserver) == 0 {
		return nil, fmt.Errorf("no provider block was found")
	}

	rserver1 := (*rserver)[0]
	var redfishClientUser, redfishClientPass string
	// if `redfish_alias` is not null, get RedfishServer from provider's `redfish_servers`.
	if err := getActiveAliasRedfishServer(pconfig, &rserver1); err != nil {
		return nil, err
	}

	if len(rserver1.User.ValueString()) > 0 {
		redfishClientUser = rserver1.User.ValueString()
	} else if len(pconfig.Username.ValueString()) > 0 {
		redfishClientUser = pconfig.Username.ValueString()
	} else {
		return nil, fmt.Errorf("error. Either provide username at provider level or resource level. Please check your configuration")
	}

	if len(rserver1.Password.ValueString()) > 0 {
		redfishClientPass = rserver1.Password.ValueString()
	} else if len(pconfig.Password.ValueString()) > 0 {
		redfishClientPass = pconfig.Password.ValueString()
	} else {
		return nil, fmt.Errorf("error. Either provide password at provider level or resource level. Please check your configuration")
	}

	if len(redfishClientUser) == 0 || len(redfishClientPass) == 0 {
		return nil, fmt.Errorf("error. Either Redfish client username or password has not been set. Please check your configuration")
	}

	clientConfig := gofish.ClientConfig{
		Endpoint:   rserver1.Endpoint.ValueString(),
		Username:   redfishClientUser,
		Password:   redfishClientPass,
		Insecure:   rserver1.SslInsecure.ValueBool(),
		HTTPClient: httpClient(rserver1.SslInsecure.ValueBool()),
	}

	api, err := gofish.Connect(clientConfig)
	if err != nil {
		return nil, fmt.Errorf("error connecting to redfish API: %w", err)
	}
	return api, nil
}

// getActiveAliasRedfishServer is a helper function to get the active alias server from provider block.
func getActiveAliasRedfishServer(pconfig *redfishProvider, rserver *models.RedfishServer) error {
	serverAlias := rserver.RedfishAlias.ValueString()
	// if `redfish_alias` is null, do nothing
	if serverAlias == "" {
		return nil
	}

	if serverAlias != "" && pconfig.Servers.IsNull() {
		return fmt.Errorf("when `redfish_alias` is not null, provider's `redfish_servers` is required")
	}

	serversMap := make(map[string]models.RedfishServerPure)
	_ = pconfig.Servers.ElementsAs(context.TODO(), &serversMap, true)
	aliasServer, ok := serversMap[serverAlias]
	if !ok {
		return fmt.Errorf("redfish_alias: %s is not key in the map of provider's `redfish_servers`", serverAlias)
	}
	rserver.Endpoint = aliasServer.Endpoint
	rserver.User = aliasServer.User
	rserver.Password = aliasServer.Password
	rserver.SslInsecure = aliasServer.SslInsecure
	return nil
}

type powerOperator struct {
	ctx     context.Context
	service *gofish.Service
	sysid   string
}

// PowerOperation Executes a power operation against the target server. It takes four arguments. The first is the reset
// type. See the struct "ResetType" at https://github.com/stmcginnis/gofish/blob/main/redfish/computersystem.go for all
// possible options. The second is maximumWaitTime which is the maximum amount of time to wait for the server to reach
// the expected power state before considering it a failure. The third is checkInterval which is how often to check the
// server's power state for updates. The last is a pointer to a gofish.Service object with which the function can
// interact with the server. It will return a tuple consisting of the server's power state at time of return and
// diagnostics
func (p powerOperator) PowerOperation(resetType string, maximumWaitTime int64, checkInterval int64) (redfish.PowerState, error) {
	const powerON redfish.PowerState = "On"
	const powerOFF redfish.PowerState = "Off"
	system, err := getSystemResource(p.service, p.sysid)
	if err != nil {
		tflog.Error(p.ctx, fmt.Sprintf("Failed to identify system: %s", err))
		return "", fmt.Errorf("failed to identify system: %w", err)
	}
	system.SetETag("")

	var targetPowerState redfish.PowerState

	if resetType == "ForceOff" || resetType == "GracefulShutdown" {
		if system.PowerState == powerOFF {
			tflog.Trace(p.ctx, "Server already powered off. No action required.")
			return redfish.OffPowerState, nil
		}
		targetPowerState = powerOFF
	}

	if resetType == "On" || resetType == "ForceOn" {
		if system.PowerState == powerON {
			tflog.Trace(p.ctx, "Server already powered on. No action required")
			return redfish.OnPowerState, nil
		}
		targetPowerState = powerON
	}

	if resetType == "ForceRestart" || resetType == "GracefulRestart" || resetType == "PowerCycle" || resetType == "Nmi" {
		// If someone asks for a reset while the server is off, change the reset type to on instead
		if system.PowerState == powerOFF {
			resetType = "On"
		}
		targetPowerState = powerON
	}

	if resetType == "PushPowerButton" {
		// In case of Push Power button toggle the current state
		if system.PowerState == powerOFF {
			targetPowerState = powerON
		} else {
			targetPowerState = powerOFF
		}
	}

	// Run the power operation against the target server
	tflog.Trace(p.ctx, fmt.Sprintf("Performing system.Reset(%s)", resetType))
	if err = system.Reset(redfish.ResetType(resetType)); err != nil {
		tflog.Warn(p.ctx, fmt.Sprintf("system.Reset returned an error: %s", err))
		return system.PowerState, err
	}

	// Wait for the server to be in the correct power state
	var totalTime int64
	for totalTime < maximumWaitTime {
		time.Sleep(time.Duration(checkInterval) * time.Second)
		totalTime += checkInterval
		tflog.Trace(p.ctx, fmt.Sprintf("Total time is %d seconds. Checking power state now.", totalTime))

		system, err := getSystemResource(p.service, p.sysid)
		if err != nil {
			tflog.Error(p.ctx, fmt.Sprintf("Failed to identify system: %s", err))
			continue
		}
		if system.PowerState == targetPowerState {
			tflog.Debug(p.ctx, "system.Reset successful")
			return system.PowerState, nil
		}
	}

	// If we've reached here it means the system never reached the appropriate target state
	// We will instead set the power state to whatever the current state is and return
	// TODO : Change to warning when updated to plugin framework
	tflog.Warn(p.ctx, "The system failed to update the server's power status within the maximum wait time specified!")
	return system.PowerState, nil
}

// Check checks iDRAC server status after provided interval until the provided timeout time
func (s *ServerStatusChecker) Check(ctx context.Context) error {
	addr, err := url.Parse(s.Endpoint)
	if err != nil {
		return err
	}
	port := addr.Port()
	if port == "" {
		port = addr.Scheme
	}
	hostPort := net.JoinHostPort(addr.Hostname(), port)

	// Intial sleep until iDRAC reboot is triggered
	if err := sleepCtx(ctx, serverStatusInitialDelay); err != nil {
		return err
	}

	err = fmt.Errorf("server status was not checked within %d seconds", s.Timeout)
	for start := time.Now(); time.Since(start) < (time.Duration(s.Timeout) * time.Second); {
		tflog.Trace(ctx, "Checking server status...")
		if ctxErr := sleepCtx(ctx, time.Duration(s.Interval)*time.Second); ctxErr != nil {
			return ctxErr
		}
		conn, dialErr := net.DialTimeout("tcp", hostPort, time.Duration(s.Interval+5)*time.Second)
		if dialErr != nil {
			err = dialErr
			continue
		}
		_ = conn.Close()
		if err = s.probe(); err == nil {
			return nil
		}
		errctx := tflog.SetField(ctx, "error", err.Error())
		tflog.Trace(errctx, "Site unreachable")
	}

	return fmt.Errorf("server %s did not become ready within %d seconds: %w", addr.Hostname(), s.Timeout, err)
}

func (s *ServerStatusChecker) probe() error {
	if s.Connect == nil {
		_, err := getSystemResource(s.Service, "")
		return err
	}
	api, err := s.Connect()
	if err != nil {
		return err
	}
	defer api.Logout()
	_, err = getSystemResource(api.Service, "")
	return err
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Checks whether the server generation is 17G and above
func isServerGenerationSeventeenAndAbove(service *gofish.Service) (bool, error) {
	managers, err := service.Managers()
	if err != nil {
		return false, err
	}

	dellManager, err := dell.Manager(managers[0])
	if err != nil {
		return false, err
	}

	dellAttributes, err := dellManager.DellAttributes()
	if err != nil {
		return false, err
	}

	idracAttributes, err := getIdracAttributes(dellAttributes)
	if err != nil {
		return false, err
	}

	serverGen := ""
	for k, v := range idracAttributes.Attributes {
		if k == "Info.1.ServerGen" && v != nil {
			serverGen = v.(string)
			break
		}
	}

	if serverGen == "" {
		return false, errors.New("server generation not found")
	}

	gen := serverGen[:len(serverGen)-1]
	genVal, err := strconv.Atoi(gen)
	if err != nil {
		return false, err
	}

	return genVal >= Seventeen, nil
}
