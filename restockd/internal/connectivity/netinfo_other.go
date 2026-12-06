//go:build !darwin

package connectivity

import "context"

func defaultRoutes() ([]defaultRoute, error) { return nil, nil }

func hardwarePorts(context.Context) map[string]string { return map[string]string{} }
