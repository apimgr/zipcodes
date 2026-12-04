package metrics

import (
	"context"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/mem"
)

func StartSystemCollector(ctx context.Context, dataDir string, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	go func() {
		collectSystem(dataDir)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				collectSystem(dataDir)
			}
		}
	}()
}

func collectSystem(dataDir string) {
	if percent, err := cpu.Percent(0, false); err == nil && len(percent) > 0 {
		SystemCPU.Set(percent[0])
	}
	if memory, err := mem.VirtualMemory(); err == nil {
		SystemMemoryUsage.Set(memory.UsedPercent)
		SystemMemoryUsed.Set(float64(memory.Used))
		SystemMemoryTotal.Set(float64(memory.Total))
	}
	if usage, err := disk.Usage(dataDir); err == nil {
		SystemDiskUsage.WithLabelValues(dataDir).Set(usage.UsedPercent)
		SystemDiskUsed.WithLabelValues(dataDir).Set(float64(usage.Used))
		SystemDiskTotal.WithLabelValues(dataDir).Set(float64(usage.Total))
	}
}

func CollectSystem(dataDir string) {
	collectSystem(dataDir)
}
