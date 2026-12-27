// SPDX-License-Identifier: Apache-2.0

package workspace

import "golang.org/x/sys/windows"

// Free returns how many bytes this user can still store in a folder, and
// whether that is known.
func Free(dir string) (uint64, bool) {
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, false
	}
	var bytes uint64
	err = windows.GetDiskFreeSpaceEx(name, &bytes, nil, nil)
	return bytes, err == nil
}
