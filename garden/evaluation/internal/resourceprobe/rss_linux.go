package resourceprobe

import "syscall"

func highWaterRSS() uint64 {
	var r syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &r) != nil {
		return 0
	}
	return uint64(r.Maxrss) * 1024
}
