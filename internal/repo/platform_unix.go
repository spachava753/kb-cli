//go:build unix

package repo

import (
	"os"
	"syscall"
)

// tryLockFile takes an exclusive advisory lock on f without waiting. It returns false
// if another process or handle holds the lock.
func tryLockFile(f *os.File) (bool, error) {
	switch err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err {
	case nil:
		return true, nil
	case syscall.EWOULDBLOCK, syscall.EINTR:
		return false, nil
	default:
		return false, err
	}
}

func unlockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

// replaceFile atomically renames from to to, replacing to if it exists.
func replaceFile(from, to string) error { return os.Rename(from, to) }
