// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

//go:build !(linux && !android) && !(android && !cgo)

package androiddns

func init() {
	// Intentionally empty function
}
