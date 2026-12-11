package diagnostics

import (
	"errors"
	"io/fs"
	"math/bits"
	"os"
	"path"
	"strconv"
	"strings"
)

// CPUCapacity is a positive, exact number of logical CPUs (quota/period or
// the number of online CPUs in the group's effective cpuset).
type CPUCapacity struct {
	Numerator   uint64 `json:"numerator,string"`
	Denominator uint64 `json:"denominator,string"`
}

// RuntimeCgroup contains the CPU and memory values available for the application.
type RuntimeCgroup struct {
	CPUUsageMicroseconds *uint64      `json:"cpu_usage_usec,string"`
	CPUCapacity          *CPUCapacity `json:"cpu_capacity"`
	CPUQuota             *CPUCapacity `json:"cpu_quota"`
	CPUQuotaUnlimited    bool         `json:"cpu_quota_unlimited,omitempty"`
	MemoryCurrentBytes   *uint64      `json:"memory_current_bytes,string"`
	MemoryMaxBytes       *uint64      `json:"memory_max_bytes,string"`
}

// SampleRuntimeCgroup reads the relevant controller files and returns a source
// key for the caller to identify series without exposing filesystem paths.
func SampleRuntimeCgroup() (RuntimeCgroup, string) {
	return sampleRuntimeCgroup(os.DirFS("/"))
}

func sampleRuntimeCgroup(root fs.FS) (RuntimeCgroup, string) {
	group := findCgroup(root)
	stats, quota, quotaKnown := group.readStats(root)
	sample := RuntimeCgroup{
		CPUUsageMicroseconds: stats.CPUUsageMicroseconds, CPUQuota: quota,
		CPUQuotaUnlimited:  quotaKnown && quota == nil,
		MemoryCurrentBytes: stats.MemoryCurrentBytes, MemoryMaxBytes: stats.MemoryMaxBytes,
	}
	if stats.CPUUsageMicroseconds != nil && quotaKnown {
		sample.CPUCapacity = group.effectiveCPUCapacity(root, quota)
	}
	return sample, group.mountRoot + ":" + group.dir
}

func cpuQuota(raw string) (*CPUCapacity, bool) {
	fields := strings.Fields(raw)
	if len(fields) != 2 {
		return nil, false
	}
	period := cgroupUint(fields[1])
	if period == nil || *period == 0 {
		return nil, false
	}
	if fields[0] == "max" {
		return nil, true
	}
	quota := cgroupUint(fields[0])
	if quota == nil || *quota == 0 {
		return nil, false
	}
	return &CPUCapacity{*quota, *period}, true
}

func (group cgroupLocation) effectiveCPUCapacity(root fs.FS, quota *CPUCapacity) *CPUCapacity {
	// A private namespace (or subtree mount) can hide constraining
	// parents. The true top-level cgroup has no cgroup.type or cpu.max.
	if group.mountRoot != "/" || group.dir == group.mount {
		return nil
	}
	for _, name := range []string{"cgroup.type", "cpu.max"} {
		if _, err := fs.Stat(root, path.Join(group.mount, name)); !errors.Is(err, fs.ErrNotExist) {
			return nil
		}
	}
	cpus := cpuSetSize(cgroupFile(root, group.dir, "cpuset.cpus.effective"))
	if cpus == 0 {
		return nil
	}
	capacity := minCapacity(&CPUCapacity{cpus, 1}, quota)
	dir := group.dir
	// The root has no quota file. Only visit visible, applicable ancestors.
	for depth := 0; depth < 64; depth++ {
		dir = path.Dir(dir)
		if dir == group.mount {
			return capacity
		}
		parent, ok := cpuQuota(cgroupFile(root, dir, "cpu.max"))
		if !ok {
			return nil
		}
		capacity = minCapacity(capacity, parent)
	}
	return nil
}

func minCapacity(a, b *CPUCapacity) *CPUCapacity {
	if b != nil {
		leftHi, leftLo := bits.Mul64(a.Numerator, b.Denominator)
		rightHi, rightLo := bits.Mul64(b.Numerator, a.Denominator)
		if rightHi < leftHi || (rightHi == leftHi && rightLo < leftLo) {
			return b
		}
	}
	return a
}

func cpuSetSize(raw string) uint64 {
	var count, previous uint64
	for cpus := range strings.SplitSeq(raw, ",") {
		first, last, ranged := strings.Cut(cpus, "-")
		lo, err := strconv.ParseUint(first, 10, 32)
		if err != nil || (count > 0 && lo <= previous) {
			return 0
		}
		hi := lo
		if ranged {
			hi, err = strconv.ParseUint(last, 10, 32)
			if err != nil || hi < lo {
				return 0
			}
		}
		count += hi - lo + 1
		previous = hi
	}
	return count
}
