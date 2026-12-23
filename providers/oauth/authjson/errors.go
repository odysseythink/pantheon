package authjson

import "errors"

// ErrLockBusy 是非阻塞 AcquireFileLock 未取到锁时的可判定哨兵错误。
// 调用方需要等待锁释放时用 errors.Is 判定后带超时/ctx 退避重试。
var ErrLockBusy = errors.New("auth lock busy")
