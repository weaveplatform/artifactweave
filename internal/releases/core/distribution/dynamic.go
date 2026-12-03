package distribution

import (
	"context"
	"errors"
	"strconv"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// ErrNoDynamic is dynamic distribution on a Distributor without
// CreateSigned: the module cannot create and sign versions, so the
// operation answers 501, as signing does.
var ErrNoDynamic = errors.New("dynamic distribution needs release bundle signing")

// DynamicVersion is every dynamic distribution's version [I]: its name is
// already unique to it.
const DynamicVersion = "1"

// DynamicName is the generated name of the version a dynamic distribution
// with tracker id sends [I]. Naming it after the tracker makes it unique,
// since tracker ids never repeat, and lets a reader find the version from
// the tracker and the tracker from the version.
func DynamicName(tracker int64) string { return "dynamic-" + strconv.FormatInt(tracker, 10) }

// DynamicRequest is a dynamic distribution's body: the rules selecting the
// edges, and the spec, project and signing passphrase of the version it
// creates.
type DynamicRequest struct {
	Rules      []model.DistributionRule
	Spec       model.BundleSpec
	ProjectKey string
	Passphrase string
}

// DynamicResult is a dynamic distribution's answer: the distribution's,
// with the generated name and version.
type DynamicResult struct {
	Result
	Name    string
	Version string
}

// Dynamic creates a version from req's spec, signs it and distributes it
// to the edges req's rules select, in one call (decision 0023,
// "Distribution"). The edges are selected before anything is written, so
// rules that select no edge leave no version behind; a spec whose queries
// select nothing is refused by the creation, which stores nothing either.
// The tracker id is drawn first and names the version (DynamicName). Should the distribution then fail, the
// version is removed again through RemoveSource.
//
// p must be an administrator. No rule, or a priority outside
// low, medium and high, is a Refusal of kernel.ErrInvalid; the creation's
// refusals keep their own errors (an invalid spec, a missing signing key
// or a wrong passphrase are kernel.ErrInvalid).
func (d *Distributor) Dynamic(ctx context.Context, p kernel.Principal, req DynamicRequest) (DynamicResult, error) {
	if d.CreateSigned == nil {
		return DynamicResult{}, ErrNoDynamic
	}
	// Creating a version is an administrator's (decision 0023 names no other
	// permission for it), and an administrator is covered on every edge, so
	// this is both rights a create followed by a distribute would check.
	if err := adminOnly(p); err != nil {
		return DynamicResult{}, err
	}
	if len(req.Rules) == 0 {
		return DynamicResult{}, refuse(kernel.ErrInvalid, "A dynamic distribution needs at least one distribution rule")
	}
	if err := validPriorities(Request{Rules: req.Rules}); err != nil {
		return DynamicResult{}, err
	}
	if _, err := d.selectTargets(ctx, req.Rules); err != nil {
		return DynamicResult{}, err
	}
	id, err := d.drawID(ctx)
	if err != nil {
		return DynamicResult{}, err
	}
	name := DynamicName(id)
	if err := d.CreateSigned(ctx, name, DynamicVersion, req.ProjectKey, req.Spec, req.Passphrase); err != nil {
		// Unwrapped: a refusal's text is the client's whole message.
		return DynamicResult{}, err
	}
	res, err := d.Distribute(ctx, p, name, DynamicVersion, Request{Rules: req.Rules, tracker: id})
	if err != nil {
		d.discard(ctx, name, DynamicVersion)
		return DynamicResult{}, err
	}
	return DynamicResult{Result: res, Name: name, Version: DynamicVersion}, nil
}

// discard removes a version whose dynamic distribution did not start. A
// failure is logged: the request already failed, and the version, signed
// and undistributed, can be deleted as any other.
func (d *Distributor) discard(ctx context.Context, name, version string) {
	if d.RemoveSource == nil {
		d.log().WarnContext(ctx, "undistributed dynamic version kept", "bundle", name, "version", version)
		return
	}
	if err := d.RemoveSource(context.WithoutCancel(ctx), name, version); err != nil {
		d.log().WarnContext(ctx, "undistributed dynamic version not removed", "bundle", name, "version", version, "error", err)
	}
}
