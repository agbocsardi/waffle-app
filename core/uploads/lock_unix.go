//go:build unix

package uploads

import (
	"os"
	"path/filepath"
	"syscall"
)

const queueLockFileName = ".queue.lock"

func lockQueueDir(dir string) (func(), error) {
	if err := os.MkdirAll(dir, queueDirPerm); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, queueLockFileName), os.O_CREATE|os.O_RDWR, queueFilePerm)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
