package diagnostics

import (
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
)

// CgroupStats describes the application's cgroup. Nil fields represent
// unavailable readings or an unlimited local controller setting.
type CgroupStats struct {
	CPUUsageMicroseconds *uint64  `json:"cpu_usage_microseconds,string"`
	CPUQuotaCores        *float64 `json:"cpu_quota_cores"`
	MemoryCurrentBytes   *uint64  `json:"memory_current_bytes,string"`
	MemoryMaxBytes       *uint64  `json:"memory_max_bytes,string"`
}

// ApplicationCgroup reads the cgroup v2 controllers for the current process.
func ApplicationCgroup() CgroupStats {
	return readCgroup(os.DirFS("/"))
}

func readCgroup(root fs.FS) CgroupStats {
	procGroup, err := fs.ReadFile(root, "proc/self/cgroup")
	if err != nil {
		return CgroupStats{}
	}
	group := ""
	for line := range strings.SplitSeq(string(procGroup), "\n") {
		if member, ok := strings.CutPrefix(line, "0::"); ok {
			group = member
			break
		}
	}
	if !path.IsAbs(group) || path.Clean(group) != group {
		return CgroupStats{}
	}
	mounts, err := fs.ReadFile(root, "proc/self/mountinfo")
	if err != nil {
		return CgroupStats{}
	}
	dir := cgroupDirectory(group, string(mounts))
	if dir == "" {
		return CgroupStats{}
	}
	read := func(file string) string {
		data, err := fs.ReadFile(root, path.Join(dir, file))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(data))
	}
	// The kernel's root cgroup lacks cgroup.type. A private cgroup
	// namespace can also report "/", but its own cgroup has a type.
	if group == "/" && read("cgroup.type") == "" {
		return CgroupStats{}
	}
	result := CgroupStats{
		MemoryCurrentBytes: cgroupUint(read("memory.current")),
		MemoryMaxBytes:     cgroupUint(read("memory.max")),
	}
	for line := range strings.SplitSeq(read("cpu.stat"), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "usage_usec" {
			result.CPUUsageMicroseconds = cgroupUint(fields[1])
			break
		}
	}
	if fields := strings.Fields(read("cpu.max")); len(fields) == 2 {
		quota, period := cgroupUint(fields[0]), cgroupUint(fields[1])
		if quota != nil && period != nil && *quota > 0 && *period > 0 {
			cores := float64(*quota) / float64(*period)
			result.CPUQuotaCores = &cores
		}
	}
	return result
}

func cgroupDirectory(group, mounts string) string {
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	directory, bestRoot := "", ""
	for line := range strings.SplitSeq(mounts, "\n") {
		before, after, ok := strings.Cut(line, " - ")
		if !ok || !strings.HasPrefix(after, "cgroup2 ") {
			continue
		}
		fields := strings.Fields(before)
		if len(fields) < 5 {
			continue
		}
		mountRoot, mountPoint := unescape.Replace(fields[3]), unescape.Replace(fields[4])
		relative, within := strings.CutPrefix(group+"/", strings.TrimSuffix(mountRoot, "/")+"/")
		if within && len(mountRoot) > len(bestRoot) {
			directory = strings.TrimPrefix(path.Join(mountPoint, relative), "/")
			bestRoot = mountRoot
		}
	}
	return directory
}

func cgroupUint(raw string) *uint64 {
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return nil
	}
	return &v
}
