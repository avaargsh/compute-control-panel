package consoleauth

import (
	"os"
	"syscall"
)

func hostInventoryGrantFilePermissions(info os.FileInfo, publisherUID, readerGID uint32) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == publisherUID && st.Gid == readerGID && st.Nlink == 1 &&
		info.Mode() == 0640 && info.Size() > 0 && info.Size() <= 64<<10
}

func hostInventoryGrantReaderAllowed(reader, publisher, group uint32, groups []int) bool {
	if reader == 0 || reader == publisher || group == 0 {
		return false
	}
	for _, gid := range groups {
		if gid >= 0 && uint32(gid) == group {
			return true
		}
	}
	return false
}
