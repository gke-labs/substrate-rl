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

	"github.com/vishvananda/netlink"
	"go.ate.dev/substrate/internal/ateworker/actornet"
	"go.ate.dev/substrate/internal/netns"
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
	addTap      func(name string, mtu int) ([]*os.File, error)
	configure   func(name string) error
}

// setupActorTap creates a persistent single-queue tap owned by the current UID/GID
// and closes the worker's FDs so Firecracker opens it by name without CAP_NET_ADMIN.
func setupActorTap(ctx context.Context, actorNetNS netns.Handle) error {
	return buildTapWith(ctx, actorTapName, tapOps{
		inNS: func(ctx context.Context, fn func(context.Context) error) error {
			return netns.Do(ctx, actorNetNS, fn)
		},
		delExisting: deleteExistingLink,
		addTap:      addSingleQueueTap,
		configure:   configureGatewayTap,
	})
}

func buildTapWith(ctx context.Context, name string, ops tapOps) error {
	var fds []*os.File
	defer func() {
		for _, f := range fds {
			_ = f.Close()
		}
	}()
	return ops.inNS(ctx, func(context.Context) error {
		ops.delExisting(name)
		created, err := ops.addTap(name, actorTapMTU)
		if err != nil {
			return fmt.Errorf("creating tap %q: %w", name, err)
		}
		fds = created
		return ops.configure(name)
	})
}

func deleteExistingLink(name string) {
	if old, err := netlink.LinkByName(name); err == nil {
		_ = netlink.LinkDel(old)
	}
}

func addSingleQueueTap(name string, mtu int) ([]*os.File, error) {
	tap := &netlink.Tuntap{
		LinkAttrs: netlink.LinkAttrs{Name: name, MTU: mtu},
		Mode:      netlink.TUNTAP_MODE_TAP,
		Flags:     netlink.TUNTAP_NO_PI | netlink.TUNTAP_VNET_HDR,
		Queues:    1,
		Owner:     uint32(os.Geteuid()),
		Group:     uint32(os.Getegid()),
	}
	err := netlink.LinkAdd(tap)
	return tap.Fds, err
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
