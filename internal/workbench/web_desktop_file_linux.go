package workbench

import (
	"os"

	"golang.org/x/sys/unix"
)

func openDesktopRegular(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
}
