package connectivity

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

const routeDefault = `   route to: default
destination: default
       mask: default
    gateway: 192.168.50.1
  interface: en0
      flags: <UP,GATEWAY,DONE,STATIC,PRCLONING,GLOBAL>
`

const summaryDHCP = `<dictionary> {
  ConnectionID : 42
  IPv4 : <array> {
    0 : <dictionary> {
      Addresses : <array> {
        0 : 192.168.50.220
      }
      ConfigMethod : DHCP
      DHCP : <dictionary> {
        Packet : op = BOOTREPLY
yiaddr = 192.168.50.220
options:
domain_name_server (ip_mult): {192.168.50.1}
router (ip_mult): {192.168.50.1}
end (none): 

        State : BOUND
      }
      Router : 192.168.50.1
      SubnetMasks : <array> {
        0 : 255.255.255.0
      }
    }
    1 : <dictionary> {
      ConfigMethod : LinkLocal
      ServiceID : LINKLOCAL-en0
    }
  }
  IPv6 : <array> {
    0 : <dictionary> {
      ConfigMethod : Automatic
    }
  }
}
`

const summaryManual = `<dictionary> {
  IPv4 : <array> {
    0 : <dictionary> {
      Addresses : <array> {
        0 : 10.0.0.5
      }
      ConfigMethod : Manual
    }
  }
}
`

func fakeRun(outputs map[string]string) Runner {
	return func(_ context.Context, name string, args ...string) (string, error) {
		out, ok := outputs[filepath.Base(name)+" "+strings.Join(args, " ")]
		if !ok {
			return "route: writing to routing socket: not in table\n", errors.New("exit status 1")
		}
		return out, nil
	}
}

func TestPrimaryAddress(t *testing.T) {
	ctx := context.Background()
	a, err := PrimaryAddress(ctx, fakeRun(map[string]string{"route -n get default": routeDefault, "ipconfig getsummary en0": summaryDHCP}))
	if err != nil || a != (Address{Interface: "en0", IPv4: "192.168.50.220", Method: "DHCP"}) || !a.Leased() || a.Manual() {
		t.Errorf("dhcp = %+v, %v", a, err)
	}
	a, err = PrimaryAddress(ctx, fakeRun(map[string]string{"route -n get default": routeDefault, "ipconfig getsummary en0": summaryManual}))
	if err != nil || a.IPv4 != "10.0.0.5" || !a.Manual() || a.Leased() {
		t.Errorf("manual = %+v, %v", a, err)
	}
	if _, err := PrimaryAddress(ctx, fakeRun(nil)); !errors.Is(err, ErrNoDefaultRoute) {
		t.Errorf("no route: %v", err)
	}
	if _, err := PrimaryAddress(ctx, fakeRun(map[string]string{"route -n get default": routeDefault, "ipconfig getsummary en0": "<dictionary> {\n}\n"})); err == nil {
		t.Error("no IPv4 should fail")
	}
}
