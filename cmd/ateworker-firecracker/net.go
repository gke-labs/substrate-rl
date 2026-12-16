//go:build linux

// Copyright 2026 The Agent Substrate Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"syscall"
	"unsafe"

	"github.com/vishvananda/netlink"
	"go.ate.dev/substrate/internal/ateworker/actornet"
	"go.ate.dev/substrate/internal/netns"
	"golang.org/x/sys/unix"
)

const (
	// Fixed MACs keep frozen guest ARP entries valid across cross-actor restores.
	gatewayMAC    = "02:a8:1e:00:00:01"
	actorGuestMAC = "02:a8:1e:00:00:02"
	actorTapName  = "tap0_kata"
	actorTapMTU   = 1500
)

var gatewayHWAddr = actornet.MustParseMAC(gatewayMAC)

type tapOps struct {
	inNS        func(context.Context, func(context.Context) error) error
	delExisting func(name string)
	addTap      func(name string, mtu int) error
	configure   func(name string) error
}

// setupActorTap creates a persistent single-queue tap owned by uid and gid and
// closes the worker's FD synchronously so Firecracker opens it by name without
// CAP_NET_ADMIN. A jailed VMM runs as its jail uid, so the tap must be its.
func setupActorTap(ctx context.Context, actorNetNS netns.Handle, uid, gid int) error {
	return buildTapWith(ctx, actorTapName, tapOps{
		inNS: func(ctx context.Context, fn func(context.Context) error) error {
			return netns.Do(ctx, actorNetNS, fn)
		},
		delExisting: deleteExistingLink,
		addTap: func(name string, mtu int) error {
			return addSingleQueueTapOwnedBy(name, mtu, uid, gid)
		},
		configure: configureGatewayTap,
	})
}

func buildTapWith(ctx context.Context, name string, ops tapOps) error {
	return ops.inNS(ctx, func(context.Context) error {
		ops.delExisting(name)
		if err := ops.addTap(name, actorTapMTU); err != nil {
			return fmt.Errorf("creating tap %q: %w", name, err)
		}
		return ops.configure(name)
	})
}

func deleteExistingLink(name string) {
	if old, err := netlink.LinkByName(name); err == nil {
		_ = netlink.LinkDel(old)
	}
}

type tunIfReq struct {
	Name  [unix.IFNAMSIZ]byte
	Flags uint16
	pad   [40 - unix.IFNAMSIZ - 2]byte
}

// addSingleQueueTap creates a persistent single-queue tap directly via /dev/net/tun
// under syscall.ForkLock.RLock (preventing concurrent subprocess clone3() calls from
// inheriting the open /dev/net/tun fd and causing EBUSY in Firecracker's TUNSETIFF)
// and closes the raw fd synchronously without registering it in Go's epoll poller.
func addSingleQueueTap(name string, mtu int) error {
	return addSingleQueueTapOwnedBy(name, mtu, os.Geteuid(), os.Getegid())
}

func addSingleQueueTapOwnedBy(name string, mtu, uid, gid int) error {
	if len(name) >= unix.IFNAMSIZ {
		return fmt.Errorf("tap name %q exceeds IFNAMSIZ-1", name)
	}
	syscall.ForkLock.RLock()
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		syscall.ForkLock.RUnlock()
		return fmt.Errorf("open /dev/net/tun: %w", err)
	}
	var req tunIfReq
	copy(req.Name[:], name)
	req.Flags = uint16(unix.IFF_TAP | unix.IFF_NO_PI | unix.IFF_VNET_HDR)
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(unix.TUNSETIFF), uintptr(unsafe.Pointer(&req)))
	if errno != 0 {
		_ = unix.Close(fd)
		syscall.ForkLock.RUnlock()
		return fmt.Errorf("TUNSETIFF %q: %w", name, errno)
	}
	_, _, errno = unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(unix.TUNSETOWNER), uintptr(uid))
	if errno != 0 {
		_ = unix.Close(fd)
		syscall.ForkLock.RUnlock()
		return fmt.Errorf("TUNSETOWNER %q: %w", name, errno)
	}
	_, _, errno = unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(unix.TUNSETGROUP), uintptr(gid))
	if errno != 0 {
		_ = unix.Close(fd)
		syscall.ForkLock.RUnlock()
		return fmt.Errorf("TUNSETGROUP %q: %w", name, errno)
	}
	_, _, errno = unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(unix.TUNSETPERSIST), 1)
	if errno != 0 {
		_ = unix.Close(fd)
		syscall.ForkLock.RUnlock()
		return fmt.Errorf("TUNSETPERSIST %q: %w", name, errno)
	}
	closeErr := unix.Close(fd)
	syscall.ForkLock.RUnlock()
	if closeErr != nil {
		return fmt.Errorf("close /dev/net/tun: %w", closeErr)
	}
	if mtu > 0 {
		if link, err := netlink.LinkByName(name); err == nil && link.Attrs().MTU != mtu {
			if err := netlink.LinkSetMTU(link, mtu); err != nil {
				return fmt.Errorf("LinkSetMTU %q: %w", name, err)
			}
		}
	}
	return nil
}

func configureGatewayTap(name string) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return err
	}
	if err := netlink.LinkSetHardwareAddr(link, gatewayHWAddr); err != nil {
		return err
	}
	if err := netlink.AddrReplace(link, actornet.HostVethAddr); err != nil {
		return err
	}
	return netlink.LinkSetUp(link)
}

func actorTapMTUOf(ctx context.Context, actorNetNS netns.Handle, name string) int {
	if actorNetNS < 0 {
		return actorTapMTU
	}
	mtu := actorTapMTU
	_ = netns.Do(ctx, actorNetNS, func(ctx context.Context) error {
		if l, err := netlink.LinkByName(name); err == nil {
			mtu = l.Attrs().MTU
		} else {
			slog.WarnContext(ctx, "Failed to read actor tap MTU; using default",
				slog.String("link", name), slog.Int("default_mtu", mtu), slog.Any("err", err))
		}
		return nil
	})
	return mtu
}
