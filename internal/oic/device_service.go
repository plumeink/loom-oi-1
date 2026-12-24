package oic

import (
	"context"
	"errors"
	"slices"

	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// A publication is an explicit part of a single operator's install plan.
// Keep the exact static Action set on the instance. A manifest may narrow
// the set; dynamic registrations and later upgrades must not widen it.
func (h *Host) approveDeviceService(ctx context.Context, plan *installPlan) error {
	if plan.Upgrade || plan.Bundle != "" || len(plan.Packages) != 1 || len(plan.Instances) != 1 ||
		!h.operatorArtifact(ctx, plan.Registry, plan.Source, plan.SHA256) {
		return errors.New("publishing requires a trusted device installation with one new instance")
	}
	pkg, i := plan.Packages[0], &plan.Instances[0]
	if pkg.Contracts["workspace"] != nil || pkg.Name == "oic" || reservedApp(pkg.Name) ||
		i.Delegation != nil || h.config.Management.InstanceManagers[i.Name].Package != "" ||
		i.Name == "workspace-manager" || i.Owner != operatorID(origin(ctx).profile) {
		return errors.New("device publication cannot grant management or workspace access")
	}
	actions := pkg.Actions
	if i.Service != nil {
		actions = i.Service.Actions
	}
	if len(actions) == 0 {
		return errors.New("no static actions to publish")
	}
	i.DevicePublisher = plan.Registry.Publisher
	i.Service = &protocol.ServiceDeclaration{Name: protocol.DeviceServiceID(plan.Host, i.Name), Actions: slices.Clone(actions)}
	i.Revision = hashValue(*i)
	return nil
}

func operatorID(p ConnectionConfig) string {
	return hashValue([]string{p.key(), p.ChannelID, "oic-" + p.ChannelID, "device:" + p.ChannelID})
}

func (a *loadedApp) operatorAllows(profile ConnectionConfig, action string) bool {
	if a.devicePublisher == "" {
		return true
	}
	s := a.spec.definition.Service
	return profile.AppManagement != nil && profile.AppManagement.Publisher == a.devicePublisher &&
		a.deviceOperator == operatorID(profile) && s != nil && (action == "" || slices.Contains(s.Actions, action))
}

func (i deviceInstance) checkDeviceUpgrade(next devicePackage) error {
	if next.Registry == nil || next.Registry.Publisher != i.DevicePublisher || next.Registry.Kind != "app" ||
		next.Name != i.Package || next.Contracts["workspace"] != nil || i.Service == nil {
		return errors.New("device service source changed")
	}
	for _, name := range i.Service.Actions {
		if !slices.Contains(next.Actions, name) || next.Service != nil && !slices.Contains(next.Service.Actions, name) {
			return errors.New("new package does not implement the approved device Service")
		}
	}
	return nil
}
