package app

import "os"

func chownStartupEntry(path string, entry os.DirEntry, uid, gid int, chown, lchown func(string, int, int) error) error {
	if entry.Type()&os.ModeSymlink != 0 {
		return lchown(path, uid, gid)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return lchown(path, uid, gid)
	}
	return chown(path, uid, gid)
}
