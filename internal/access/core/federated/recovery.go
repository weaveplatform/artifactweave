package federated

import "context"

// Enabled implements authn.External and feeds both internal password
// force-on sites (authn's forceInternalPasswords and
// ldap.Service.ExternalEnabled): whether any provider the registry returns
// now is enabled. A source or settings error, and two providers sharing a
// name, count as a failed read, which writes no switch.
//
// Recovery (research 44, XR-09; ADR 0019, Constraints): an enabled
// provider keeps the internal password switch off, but never makes it
// impossible to turn back on. An administrator access token always works,
// whatever the switch and whatever every IdP answers, and the switch
// written on through the security API keeps the local password form usable;
// no provider write overwrites it, and an internal password is checked
// without asking any provider.
func (l *Logins) Enabled(ctx context.Context) (bool, error) {
	ps, err := l.Registry.Providers(ctx)
	if err != nil {
		return false, err
	}
	for _, p := range ps {
		s, err := p.Settings(ctx)
		if err != nil {
			return false, err //nolint:wrapcheck // the provider names its error
		}
		if s.Enabled {
			return true, nil
		}
	}
	return false, nil
}
