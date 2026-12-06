//go:build !darwin

package connectivity

import (
	"context"
	"net/netip"
)

func defaultRoutes() ([]defaultRoute, error) { return nil, nil }

func hardwarePorts(context.Context) map[string]string { return map[string]string{} }

func routerMAC(int, netip.Addr) (string, error) { return "", ErrRouterMACUnknown }
