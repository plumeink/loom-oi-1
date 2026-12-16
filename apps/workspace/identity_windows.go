package workspace

import (
	"os"
	"syscall"
)

func fileID(f *os.File, _ os.FileInfo) string {
	var info syscall.ByHandleFileInformation
	if syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info) != nil {
		return ""
	}
	return digest([]uint32{info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow, info.CreationTime.HighDateTime, info.CreationTime.LowDateTime})
}
