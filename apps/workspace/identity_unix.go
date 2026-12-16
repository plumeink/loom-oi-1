//go:build !windows

package workspace

import (
	"os"
	"syscall"
)

func fileID(_ *os.File, st os.FileInfo) string {
	info, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return digest([]uint64{uint64(info.Dev), uint64(info.Ino)})
}
