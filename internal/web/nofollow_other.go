//go:build !unix

package web

// syscallNoFollow is unavailable here; os.Root and O_EXCL still refuse
// symlinks that escape the export folder or already exist at the name.
const syscallNoFollow = 0
