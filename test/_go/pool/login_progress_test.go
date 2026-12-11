package pool

import (
	"fmt"
	"testing"
)

func TestLoginProgressCoalescesAndBoundsHistory(t *testing.T) {
	job := &loginJob{}
	job.recordProgress("worker", "running", "准备隔离的账号任务")
	job.recordProgress("worker", "running", "准备隔离的账号任务")
	if len(job.history) != 1 || job.view.Progress != job.history[0] {
		t.Fatal("identical updates should be coalesced")
	}
	for i := 0; i < loginHistoryLimit+10; i++ {
		job.recordProgress("mail_folder", "running", fmt.Sprintf("folder-%d", i))
	}
	if len(job.history) != loginHistoryLimit || job.history[0].Detail != "folder-10" {
		t.Fatalf("unexpected bounded history: %d steps, oldest %q", len(job.history), job.history[0].Detail)
	}
	job.recordProgress(job.view.Progress.Stage, "failed", "无法打开文件夹")
	if job.view.Progress.Label != "检查收信文件夹" || job.view.Progress.Status != "failed" {
		t.Fatalf("failure lost its stage: %+v", job.view.Progress)
	}
}
