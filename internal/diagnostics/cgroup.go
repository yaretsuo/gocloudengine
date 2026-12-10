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

type cgroupLocation struct {
	dir, mount, mountRoot string
}

func readCgroup(root fs.FS) CgroupStats {
	stats, _, _ := findCgroup(root).readStats(root)
	return stats
}

func findCgroup(root fs.FS) cgroupLocation {
	procGroup, err := fs.ReadFile(root, "proc/self/cgroup")
	if err != nil {
		return cgroupLocation{}
	}
	group := ""
	for line := range strings.SplitSeq(string(procGroup), "\n") {
		if member, ok := strings.CutPrefix(line, "0::"); ok {
			group = member
			break
		}
	}
	if !path.IsAbs(group) || path.Clean(group) != group {
		return cgroupLocation{}
	}
	mounts, err := fs.ReadFile(root, "proc/self/mountinfo")
	if err != nil {
		return cgroupLocation{}
	}
	return cgroupDirectory(group, string(mounts))
}

func (group cgroupLocation) readStats(root fs.FS) (CgroupStats, *CPUCapacity, bool) {
	if group.dir == "" {
		return CgroupStats{}, nil, false
	}
	cpuMax := cgroupFile(root, group.dir, "cpu.max")
	quota, quotaKnown := cpuQuota(cpuMax)
	maximum := cgroupFile(root, group.dir, "memory.max")
	// At the real hierarchy root, counters could describe the whole host.
	// Use controller files as additional evidence of an application cgroup:
	// Docker can present a private mount at "/" as well.
	if group.dir == group.mount && group.mountRoot == "/" &&
		maximum == "" && cgroupFile(root, group.dir, "cgroup.type") == "" &&
		cpuMax == "" {
		return CgroupStats{}, nil, false
	}
	result := CgroupStats{
		MemoryCurrentBytes: cgroupUint(cgroupFile(root, group.dir, "memory.current")),
		MemoryMaxBytes:     cgroupUint(maximum),
	}
	for line := range strings.SplitSeq(cgroupFile(root, group.dir, "cpu.stat"), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "usage_usec" {
			result.CPUUsageMicroseconds = cgroupUint(fields[1])
			break
		}
	}
	if quota != nil {
		cores := float64(quota.Numerator) / float64(quota.Denominator)
		result.CPUQuotaCores = &cores
	}
	return result, quota, quotaKnown
}

func cgroupDirectory(group, mounts string) cgroupLocation {
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var best cgroupLocation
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
		if within && len(mountRoot) > len(best.mountRoot) {
			mount := strings.TrimPrefix(mountPoint, "/")
			best = cgroupLocation{path.Join(mount, relative), mount, mountRoot}
		}
	}
	return best
}

func cgroupFile(root fs.FS, dir, file string) string {
	data, err := fs.ReadFile(root, path.Join(dir, file))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func cgroupUint(raw string) *uint64 {
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return nil
	}
	return &v
}
