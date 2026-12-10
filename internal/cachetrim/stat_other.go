//go:build !unix

package cachetrim

import "io/fs"

type fileID struct{}

func idOf(fs.FileInfo) (fileID, bool) { return fileID{}, false }

func links(fs.FileInfo) uint64 { return 1 }

func onDisk(info fs.FileInfo) int64 { return info.Size() }

func lock(string) (func(), bool) { return func() {}, true }
