package users

import "testing"

// Parse only: fuzzing must never allocate Argon2's work-factor memory.
func FuzzPHC(f *testing.F) {
	f.Add("$argon2id$v=19$m=65536,t=2,p=4$YWJjZGVmZ2hpamtsbW5vcA$YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXowMTIzNDU")
	f.Add("$argon2id$v=19$m=4294967295,t=1,p=0$$")
	f.Fuzz(func(t *testing.T, value string) {
		if len(value) > 8192 {
			return
		}
		p, salt, key, err := parsePHC(value)
		if err != nil {
			return
		}
		if p.memory < 8192 || p.memory > 262144 || p.iterations < 1 || p.iterations > 10 || p.parallelism < 1 || p.parallelism > 16 || len(salt) < 8 || len(salt) > 64 || len(key) < 16 || len(key) > 64 {
			t.Fatal("accepted unbounded PHC")
		}
	})
}
