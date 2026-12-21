package main

// Warning when the documents are stored somewhere that will not survive a redeploy. In a container the
// data folder needs a named volume or a host folder mounted on it. Without one Docker either writes into
// the container itself or (because the image declares VOLUME /data) creates a new anonymous volume for
// every new container, so an upgrade starts from an empty library.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type StorageStatus struct {
	Persistent bool   `json:"persistent"`
	Warning    string `json:"warning,omitempty"`
}

var anonVolumeRe = regexp.MustCompile(`/volumes/[0-9a-f]{64}/_data$`)

const storageFix = " Give the container a permanent volume (for example letterbox-data:/data) before you add anything you need to keep."

// classifyStorage reads /proc/self/mountinfo text and judges the mount that holds dir.
func classifyStorage(mountinfo, dir string) StorageStatus {
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\134`, `\`)
	var point, root, fstype string
	for _, line := range strings.Split(mountinfo, "\n") {
		f := strings.Fields(line)
		if len(f) < 7 {
			continue
		}
		mp := unescape.Replace(f[4])
		if mp != "/" && dir != mp && !strings.HasPrefix(dir, mp+"/") {
			continue
		}
		if len(mp) < len(point) { // keep the deepest mount; a later one at the same place wins
			continue
		}
		point, root, fstype = mp, unescape.Replace(f[3]), ""
		for i := 6; i < len(f)-1; i++ {
			if f[i] == "-" {
				fstype = f[i+1]
				break
			}
		}
	}
	switch {
	case point == "": // could not tell: say nothing rather than cry wolf
		return StorageStatus{Persistent: true}
	case point == "/":
		return StorageStatus{Warning: "Your documents are being saved inside the container and will be lost when it is replaced." + storageFix}
	case fstype == "tmpfs" || fstype == "ramfs":
		return StorageStatus{Warning: "Your documents are being saved in memory and will be lost on restart." + storageFix}
	case anonVolumeRe.MatchString(root):
		return StorageStatus{Warning: "Your documents are in a temporary (unnamed) Docker volume. The next redeploy will start with an empty library." + storageFix}
	}
	return StorageStatus{Persistent: true}
}

func inContainer() bool {
	return fileExists("/.dockerenv") || fileExists("/run/.containerenv") || os.Getenv("KUBERNETES_SERVICE_HOST") != ""
}

// storageStatus is only ever a warning inside a container: a normal install keeps its files on disk.
var storageStatus = func() StorageStatus {
	if !inContainer() {
		return StorageStatus{Persistent: true}
	}
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return StorageStatus{Persistent: true}
	}
	dir := dataDir()
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return classifyStorage(string(b), dir)
}
