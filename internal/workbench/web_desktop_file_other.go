//go:build !linux

package workbench

import "os"

func openDesktopRegular(*os.Root, string) (*os.File, error) {
	return nil, os.ErrPermission
}
