//go:build windows

// host_job_windows.go — 把宿主子进程挂进本进程的 Job Object
// （JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE）：Go 服务无论怎么死，宿主都会被
// 带走，不留孤儿 Node。
package pluginhost

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32Job            = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW   = kernel32Job.NewProc("CreateJobObjectW")
	procSetInformationJob  = kernel32Job.NewProc("SetInformationJobObject")
	procAssignProcessToJob = kernel32Job.NewProc("AssignProcessToJobObject")
	procCloseHandle        = kernel32Job.NewProc("CloseHandle")
)

// jobObject 是本进程的作业对象（懒创建，进程退出时由句柄关闭一并清理）。
var (
	jobObjectOnce sync.Once
	jobObject     windows.Handle
	jobObjectErr  error
)

type jobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type ioCounters struct{ _ [6]uint64 }

type jobObjectExtendedLimitInformation struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

const jobObjectLimitKillOnJobClose = 0x00002000
const jobObjectExtendedLimitInformationSize = 144 // sizeof(JOBOBJECT_EXTENDED_LIMIT_INFORMATION)

func sharedJobObject() (windows.Handle, error) {
	jobObjectOnce.Do(func() {
		handle, _, err := procCreateJobObjectW.Call(0, 0)
		if handle == 0 {
			jobObjectErr = err
			return
		}
		job := windows.Handle(handle)
		var info jobObjectExtendedLimitInformation
		info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
		if ret, _, err := procSetInformationJob.Call(
			uintptr(job),
			jobObjectExtendedLimitInformationClass,
			uintptr(unsafe.Pointer(&info)),
			jobObjectExtendedLimitInformationSize,
		); ret == 0 {
			_, _, _ = procCloseHandle.Call(uintptr(job))
			jobObjectErr = err
			return
		}
		jobObject = job
	})
	return jobObject, jobObjectErr
}

const (
	jobObjectExtendedLimitInformationClass = 9 // JobObjectExtendedLimitInformation
)

// attachHostToJobObject 把宿主进程挂进共享作业对象；失败只是少了兜底。
func attachHostToJobObject(cmd *exec.Cmd) {
	job, err := sharedJobObject()
	if err != nil || cmd.Process == nil {
		return
	}
	handle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		return
	}
	_, _, _ = procAssignProcessToJob.Call(uintptr(job), uintptr(handle))
	_, _, _ = procCloseHandle.Call(uintptr(handle))
}
