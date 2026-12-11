package diagnostics

import (
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

func TestApplicationCgroupUnavailable(t *testing.T) {
	const rootMount = "19 1 0:29 / /sys/fs/cgroup ro - cgroup2 cgroup rw\n"
	for _, tc := range []struct {
		name, membership, mounts string
	}{
		{"missing membership", "", rootMount},
		{"v1 only", "4:cpu:/app\n", rootMount},
		{"host root", "0::/\n", rootMount},
		{"outside mount namespace", "0::/../app\n", rootMount},
		{"missing mount", "0::/app\n", ""},
		{"unrelated mount", "0::/app\n", "19 1 0:29 /other /sys/fs/cgroup ro - cgroup2 cgroup rw\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fsys := fstest.MapFS{
				"proc/self/cgroup":          {Data: []byte(tc.membership)},
				"proc/self/mountinfo":       {Data: []byte(tc.mounts)},
				"sys/fs/cgroup/cpu.stat":    {Data: []byte("usage_usec 999999\n")},
				"sys/fs/cgroup/app/cpu.max": {Data: []byte("max 100000\n")},
			}
			require.Equal(t, CgroupStats{}, readCgroup(fsys))
		})
	}
}

func TestApplicationCgroupScopedReadings(t *testing.T) {
	fsys := fstest.MapFS{
		"proc/self/cgroup": {Data: []byte("0::/service/app\n")},
		"proc/self/mountinfo": {Data: []byte("19 1 0:29 / /sys/fs/cgroup ro - cgroup2 cgroup rw\n" +
			"20 1 0:29 /service /run/cgroups\\040app ro - cgroup2 cgroup rw\n")},
		"sys/fs/cgroup/cpu.stat":             {Data: []byte("usage_usec 999\n")},
		"run/cgroups app/app/cpu.stat":       {Data: []byte("other 999\nusage_usec 0\n")},
		"run/cgroups app/app/cpu.max":        {Data: []byte("50000 100000\n")},
		"run/cgroups app/app/memory.current": {Data: []byte("1234567890123456789\n")},
		"run/cgroups app/app/memory.max":     {Data: []byte("max\n")},
	}
	result := readCgroup(fsys)
	require.NotNil(t, result.CPUUsageMicroseconds)
	require.Zero(t, *result.CPUUsageMicroseconds)
	require.NotNil(t, result.CPUQuotaCores)
	require.Equal(t, 0.5, *result.CPUQuotaCores)
	require.NotNil(t, result.MemoryCurrentBytes)
	require.Equal(t, uint64(1234567890123456789), *result.MemoryCurrentBytes)
	require.Nil(t, result.MemoryMaxBytes)

	// A namespaced root can be the application's own cgroup.
	fsys = fstest.MapFS{
		"proc/self/cgroup":             {Data: []byte("0::/\n")},
		"proc/self/mountinfo":          {Data: []byte("19 1 0:29 / /sys/fs/cgroup ro - cgroup2 cgroup rw\n")},
		"sys/fs/cgroup/cgroup.type":    {Data: []byte("domain\n")},
		"sys/fs/cgroup/memory.max":     {Data: []byte("1073741824\n")},
		"sys/fs/cgroup/memory.current": {Data: []byte("invalid\n")},
	}
	result = readCgroup(fsys)
	require.Nil(t, result.MemoryCurrentBytes)
	require.NotNil(t, result.MemoryMaxBytes)
	require.Equal(t, uint64(1<<30), *result.MemoryMaxBytes)
}

func TestRuntimeCgroupCapacity(t *testing.T) {
	const rootMount = "19 1 0:29 / /sys/fs/cgroup ro - cgroup2 cgroup rw\n"
	fsys := fstest.MapFS{
		"proc/self/cgroup":                                {Data: []byte("0::/service/app\n")},
		"proc/self/mountinfo":                             {Data: []byte(rootMount)},
		"sys/fs/cgroup/service/app/cpu.stat":              {Data: []byte("usage_usec 9223372036854775807\n")},
		"sys/fs/cgroup/service/app/cpu.max":               {Data: []byte("300000 100000\n")},
		"sys/fs/cgroup/service/app/cpuset.cpus.effective": {Data: []byte("1,4-5\n")},
		"sys/fs/cgroup/service/cpu.max":                   {Data: []byte("25000 100000\n")},
	}
	result, source := sampleRuntimeCgroup(fsys)
	require.Equal(t, "/:sys/fs/cgroup/service/app", source)
	require.Equal(t, uint64(9223372036854775807), *result.CPUUsageMicroseconds)
	require.Equal(t, &CPUCapacity{25000, 100000}, result.CPUCapacity)
	require.Equal(t, &CPUCapacity{300000, 100000}, result.CPUQuota)
	fsys["sys/fs/cgroup/service/app/cpu.max"] = &fstest.MapFile{Data: []byte("max 100000\n")}
	fsys["sys/fs/cgroup/service/cpu.max"] = &fstest.MapFile{Data: []byte("max 100000\n")}
	result, _ = sampleRuntimeCgroup(fsys)
	require.Equal(t, &CPUCapacity{3, 1}, result.CPUCapacity)
	require.True(t, result.CPUQuotaUnlimited)
	delete(fsys, "sys/fs/cgroup/service/cpu.max")
	result, _ = sampleRuntimeCgroup(fsys)
	require.Nil(t, result.CPUCapacity)

	// A Docker private namespace reports "/" and can hide arbitrarily
	// constraining parents. The visible counters and quota are still usable.
	fsys = fstest.MapFS{
		"proc/self/cgroup":                    {Data: []byte("0::/\n")},
		"proc/self/mountinfo":                 {Data: []byte(rootMount)},
		"sys/fs/cgroup/cpu.stat":              {Data: []byte("usage_usec 321\n")},
		"sys/fs/cgroup/cpu.max":               {Data: []byte("50000 100000\n")},
		"sys/fs/cgroup/cpuset.cpus.effective": {Data: []byte("0-11\n")},
		"sys/fs/cgroup/memory.current":        {Data: []byte("0\n")},
		"sys/fs/cgroup/memory.max":            {Data: []byte("268435456\n")},
	}
	result, _ = sampleRuntimeCgroup(fsys)
	require.Nil(t, result.CPUCapacity)
	require.Equal(t, &CPUCapacity{50000, 100000}, result.CPUQuota)
	require.Equal(t, uint64(321), *result.CPUUsageMicroseconds)
	require.Zero(t, *result.MemoryCurrentBytes)
	require.Equal(t, uint64(268435456), *result.MemoryMaxBytes)
	fsys["proc/self/cgroup"] = &fstest.MapFile{Data: []byte("0::/nested\n")}
	fsys["sys/fs/cgroup/nested/cpu.stat"] = &fstest.MapFile{Data: []byte("usage_usec 4\n")}
	fsys["sys/fs/cgroup/nested/cpu.max"] = &fstest.MapFile{Data: []byte("max 100000\n")}
	fsys["sys/fs/cgroup/nested/cpuset.cpus.effective"] = &fstest.MapFile{Data: []byte("0\n")}
	result, source = sampleRuntimeCgroup(fsys)
	require.Nil(t, result.CPUCapacity)
	require.Equal(t, "/:sys/fs/cgroup/nested", source)
}
