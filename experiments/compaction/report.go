package main

type pairResult struct {
	Pair pair
	Arms map[string][]taskResult
}

type armTotals struct {
	Attempts          int
	Passed            int
	CostUSD           float64
	CostPerSuccessUSD *float64
	UnknownUsage      int
	ReservedUnknown   float64
}

type pairReport struct {
	pairResult
	Complete         bool
	FirstCheaperTurn *int
}

type cellReport struct {
	Arms map[string]armTotals
}

type pilotReport struct {
	Pairs []pairReport
	Cells map[string]cellReport
}

func buildReport(pairs []pairResult) pilotReport {
	report := pilotReport{Cells: make(map[string]cellReport)}
	for _, result := range pairs {
		control, treatment := result.Arms[continuous], result.Arms[compact]
		comparison := pairReport{pairResult: result, Complete: completeArm(control) && completeArm(treatment)}
		if comparison.Complete {
			var controlCost, treatmentCost float64
			for i, task := range control {
				controlCost += task.Primary.CostUSD + task.Summary.CostUSD
				treatmentCost += treatment[i].Primary.CostUSD + treatment[i].Summary.CostUSD
				if treatmentCost < controlCost {
					turn := i + 1
					comparison.FirstCheaperTurn = &turn
					break
				}
			}
		}
		report.Pairs = append(report.Pairs, comparison)

		key := result.Pair.Workload + "/" + result.Pair.Cadence
		cell, ok := report.Cells[key]
		if !ok {
			cell = cellReport{Arms: make(map[string]armTotals)}
			report.Cells[key] = cell
		}
		for arm, tasks := range result.Arms {
			totals := cell.Arms[arm]
			for _, task := range tasks {
				totals.Attempts++
				if task.Passed {
					totals.Passed++
				}
				totals.CostUSD += task.Primary.CostUSD + task.Summary.CostUSD
				totals.UnknownUsage += task.Primary.UnknownUsage + task.Summary.UnknownUsage
				totals.ReservedUnknown += task.Primary.ReservedUnknown + task.Summary.ReservedUnknown
			}
			if totals.Passed > 0 {
				average := totals.CostUSD / float64(totals.Passed)
				totals.CostPerSuccessUSD = &average
			}
			cell.Arms[arm] = totals
		}
	}
	return report
}

func completeArm(tasks []taskResult) bool {
	if len(tasks) != taskCount {
		return false
	}
	for i, task := range tasks {
		if task.Turn != i+1 || task.Primary.UnknownUsage != 0 || task.Summary.UnknownUsage != 0 {
			return false
		}
	}
	return true
}
