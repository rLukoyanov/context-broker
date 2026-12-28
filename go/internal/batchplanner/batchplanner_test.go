package batchplanner

import "testing"

func TestGreedySuboptimalSwapImproved(t *testing.T) {
	in := Input{
		Sessions: 2, Tasks: 2,
		Scores: [][]float64{
			{10, 9},
			{9, 1},
		},
	}
	res := Solve(in)
	if len(res.Assignments) != 2 {
		t.Fatalf("assignments=%v", res.Assignments)
	}
	bySession := map[int]int{}
	for _, a := range res.Assignments {
		bySession[a.Session] = a.Task
	}
	if bySession[0] != 1 || bySession[1] != 0 {
		t.Fatalf("expected swapped assignment S0->T1, S1->T0; got %v", bySession)
	}
	if res.GreedyScore != 11 || res.OptimizedScore != 18 || res.Swaps < 1 {
		t.Fatalf("greedy=%v optimized=%v swaps=%d", res.GreedyScore, res.OptimizedScore, res.Swaps)
	}
}

func TestEmptySlotFilledBySwapAndIneligibleIgnored(t *testing.T) {
	in := Input{
		Sessions: 2, Tasks: 2,
		Scores: [][]float64{
			{10, 8},
			{9, -1}, // task 1 ineligible for session 1
		},
	}
	res := Solve(in)
	if len(res.Assignments) != 2 || res.OptimizedScore != 17 {
		t.Fatalf("result=%+v", res)
	}
	for _, a := range res.Assignments {
		if a.Score < 0 {
			t.Fatalf("ineligible assignment selected: %+v", a)
		}
	}
}

func TestPoolCapacityAndTaskConflictRespected(t *testing.T) {
	in := Input{
		Sessions: 3, Tasks: 3,
		Scores: [][]float64{
			{100, 90, 1},
			{80, 70, 60},
			{10, 10, 10},
		},
		TaskPool:     []int{0, 0, 1},
		PoolCapacity: []int{1, 1},
		Conflict: [][]bool{
			{false, false, true}, // T0 conflicts with T2
			{false, false, false},
			{true, false, false},
		},
	}
	res := Solve(in)
	if len(res.Assignments) != 1 || res.Assignments[0].Task != 0 || res.OptimizedScore != 100 {
		t.Fatalf("result=%+v", res)
	}
}

func TestPoolCapacityAllowsDifferentPoolsAndNoConflicts(t *testing.T) {
	in := Input{
		Sessions: 2, Tasks: 3,
		Scores: [][]float64{
			{10, 9, 8},
			{7, 6, 5},
		},
		TaskPool:     []int{0, 0, 1},
		PoolCapacity: []int{1, 1},
	}
	res := Solve(in)
	if len(res.Assignments) != 2 {
		t.Fatalf("result=%+v", res)
	}
	poolCounts := map[int]int{}
	for _, a := range res.Assignments {
		poolCounts[in.TaskPool[a.Task]]++
	}
	if poolCounts[0] > 1 || poolCounts[1] > 1 {
		t.Fatalf("pool capacity violated: %v (%+v)", poolCounts, res.Assignments)
	}
	if res.OptimizedScore < res.GreedyScore {
		t.Fatalf("optimizer made result worse: greedy=%v optimized=%v", res.GreedyScore, res.OptimizedScore)
	}
}

func TestNoSessionsOrTasks(t *testing.T) {
	if res := Solve(Input{}); len(res.Assignments) != 0 || res.OptimizedScore != 0 {
		t.Fatalf("empty input result=%+v", res)
	}
	if res := Solve(Input{Sessions: 1, Tasks: 1, Scores: [][]float64{{-1}}}); len(res.Assignments) != 0 {
		t.Fatalf("all ineligible result=%+v", res)
	}
}
