//go:build darwin

package adminapi

import "golang.org/x/sys/unix"

func peerCred(fd int) peer {
	x, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return peer{err: err}
	}
	p := peer{uid: x.Uid}
	for i := 0; i < int(x.Ngroups) && i < len(x.Groups); i++ {
		p.groups = append(p.groups, x.Groups[i])
	}
	return p
}
