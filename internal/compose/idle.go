package compose

import "errors"

// CheckIdlePolicy checks the prepared model before enabling sleep and on
// each transition. Compose can refresh a mounted input on start. URL wake
// cannot supply the environment used by the original interactive start.
func CheckIdlePolicy(model any) error {
	invalid := errors.New("cannot check auto sleep requirements")
	m, _ := asMap(model)
	services, _ := asMap(m["services"])
	if len(services) == 0 {
		return invalid
	}
	for _, raw := range services {
		svc, ok := asMap(raw)
		if !ok {
			return invalid
		}
		restart, ok := svc["restart"].(string)
		if !ok && svc["restart"] != nil {
			return invalid
		}
		if restart == "always" {
			return errors.New("auto sleep needs a restart policy other than always")
		}
		// Only runtime mounts matter. Wake never rebuilds an image.
		for _, kind := range []string{"secrets", "configs"} {
			if svc[kind] == nil {
				continue
			}
			mounts, ok := asList(svc[kind])
			if !ok {
				return invalid
			}
			defs, _ := asMap(m[kind])
			for _, mount := range mounts {
				name := secretEntryName(mount)
				source, ok := asMap(defs[name])
				if name == "" || !ok {
					return invalid
				}
				if _, dynamic := source["environment"]; dynamic {
					return errors.New("environment-backed secrets and configs need a manual start")
				}
			}
		}
	}
	return nil
}
