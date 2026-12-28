// Package batchplanner implements a small deterministic batch assignment
// optimizer for scheduling one next task per session ("next wave").
//
// It is a pure local-search solver (no external CP-SAT/MIP dependency):
//  1. greedy assignment over all eligible (session, task) pairs sorted by score;
//  2. local search: pairwise swaps between assigned sessions and single-slot
//     replacements with unassigned tasks while improving total score;
//  3. optional constraints: one task per task id, one slot per session, task
//     pool capacities, and task-task write-scope conflicts (for example path
//     locks that cannot be held concurrently).
//
// The service layer builds the score matrix from context deltas and scoring v0;
// this package only solves the assignment problem and is unit-testable without
// a database.
package batchplanner

import (
	"math"
	"sort"
)

const eps = 1e-9

// Input is the assignment problem:
//   - Scores[session][task]: non-negative objective value; negative = ineligible;
//   - TaskPool[t]/PoolCapacity[p]: optional per-pool capacity limits on how many
//     tasks from pool p may be assigned concurrently (nil disables the check);
//   - Conflict[a][b]: true if tasks a and b cannot be assigned together
//     (for example overlapping write scopes); nil disables the check.
type Input struct {
	Sessions     int
	Tasks        int
	Scores       [][]float64
	TaskPool     []int
	PoolCapacity []int
	Conflict     [][]bool
	MaxPasses    int
}

// Assignment is one selected (session, task) pair.
type Assignment struct {
	Session int     `json:"session"`
	Task    int     `json:"task"`
	Score   float64 `json:"score"`
}

// Result is the optimized assignment plus optimization diagnostics.
type Result struct {
	Assignments    []Assignment `json:"assignments"`
	GreedyScore    float64      `json:"greedy_score"`
	OptimizedScore float64      `json:"optimized_score"`
	Swaps          int          `json:"swaps"`
	Replacements   int          `json:"replacements"`
	Passes         int          `json:"passes"`
}

func (in Input) score(s, t int) (float64, bool) {
	if s < 0 || s >= in.Sessions || t < 0 || t >= in.Tasks || s >= len(in.Scores) {
		return 0, false
	}
	row := in.Scores[s]
	if t >= len(row) {
		return 0, false
	}
	v := row[t]
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func (in Input) pool(t int) int {
	if len(in.TaskPool) == 0 || t < 0 || t >= len(in.TaskPool) {
		return -1
	}
	return in.TaskPool[t]
}

func (in Input) poolCapped() bool { return len(in.PoolCapacity) > 0 && len(in.TaskPool) > 0 }

func (in Input) conflict(a, b int) bool {
	if a < 0 || b < 0 || len(in.Conflict) == 0 || a >= len(in.Conflict) || b >= len(in.Conflict[a]) {
		return false
	}
	return in.Conflict[a][b]
}

// Solve finds the best assignment found by greedy initialization + local search.
func Solve(in Input) Result {
	res := Result{Assignments: []Assignment{}}
	if in.Sessions <= 0 || in.Tasks <= 0 || len(in.Scores) == 0 {
		return res
	}
	maxPasses := in.MaxPasses
	if maxPasses <= 0 {
		maxPasses = len(in.Scores)*2 + 10
		if maxPasses > 100 {
			maxPasses = 100
		}
	}

	// One slot per session (batch planner assigns the next task per session).
	slotTask := make([]int, in.Sessions)
	for i := range slotTask {
		slotTask[i] = -1
	}
	taskUsed := make([]bool, in.Tasks)
	poolUsed := make([]int, len(in.PoolCapacity))

	conflictsSelected := func(t int, skip int) bool {
		for other := 0; other < in.Tasks; other++ {
			if other == t || other == skip || !taskUsed[other] {
				continue
			}
			if in.conflict(t, other) {
				return true
			}
		}
		return false
	}
	poolHasCapacity := func(t int) bool {
		if !in.poolCapped() {
			return true
		}
		p := in.pool(t)
		if p < 0 || p >= len(in.PoolCapacity) {
			return true
		}
		return poolUsed[p] < in.PoolCapacity[p]
	}

	// 1. Greedy: sort all eligible pairs by score descending.
	type pair struct {
		s, t  int
		score float64
	}
	pairs := []pair{}
	for s := 0; s < in.Sessions; s++ {
		for t := 0; t < in.Tasks; t++ {
			if sc, ok := in.score(s, t); ok && sc > 0 {
				pairs = append(pairs, pair{s: s, t: t, score: sc})
			}
		}
	}
	sort.SliceStable(pairs, func(i, j int) bool {
		if pairs[i].score != pairs[j].score {
			return pairs[i].score > pairs[j].score
		}
		if pairs[i].s != pairs[j].s {
			return pairs[i].s < pairs[j].s
		}
		return pairs[i].t < pairs[j].t
	})
	total := 0.0
	for _, p := range pairs {
		if slotTask[p.s] != -1 || taskUsed[p.t] {
			continue
		}
		if !poolHasCapacity(p.t) || conflictsSelected(p.t, -1) {
			continue
		}
		slotTask[p.s] = p.t
		taskUsed[p.t] = true
		if in.poolCapped() {
			if pool := in.pool(p.t); pool >= 0 && pool < len(poolUsed) {
				poolUsed[pool]++
			}
		}
		total += p.score
	}
	res.GreedyScore = total

	// 2. Local search passes: swaps between assigned sessions, then replacements
	// of a selected/empty slot with an unassigned task.
	for pass := 0; pass < maxPasses; pass++ {
		improved := false

		// 2a. Pairwise swaps (selected task set and pool counts are unchanged,
		// so only eligibility scores need to be checked).
		for s1 := 0; s1 < in.Sessions; s1++ {
			t1 := slotTask[s1]
			if t1 < 0 {
				continue
			}
			for s2 := s1 + 1; s2 < in.Sessions; s2++ {
				t2 := slotTask[s2]
				if t2 < 0 {
					continue
				}
				s1t2, ok1 := in.score(s1, t2)
				s2t1, ok2 := in.score(s2, t1)
				if !ok1 || !ok2 {
					continue
				}
				old1, _ := in.score(s1, t1)
				old2, _ := in.score(s2, t2)
				if s1t2+s2t1 <= old1+old2+eps {
					continue
				}
				slotTask[s1], slotTask[s2] = t2, t1
				total += (s1t2 + s2t1) - (old1 + old2)
				res.Swaps++
				improved = true
			}
		}

		// 2a2. Fill an empty session slot by moving a task from a donor session
		// and assigning a previously unassigned task to the donor. This is a
		// two-step augmentation that a pure swap (both slots occupied) and a pure
		// replacement (one slot) cannot find.
		for s := 0; s < in.Sessions; s++ {
			if slotTask[s] != -1 {
				continue
			}
			bestGain := eps
			bestDonor, bestMovedTask, bestNewTask := -1, -1, -1
			for donor := 0; donor < in.Sessions; donor++ {
				if donor == s {
					continue
				}
				tMoved := slotTask[donor]
				if tMoved < 0 || taskUsed[tMoved] == false {
					continue
				}
				scMove, ok := in.score(s, tMoved)
				if !ok {
					continue
				}
				oldDonor, _ := in.score(donor, tMoved)
				for tNew := 0; tNew < in.Tasks; tNew++ {
					if tNew == tMoved || taskUsed[tNew] {
						continue
					}
					scNew, ok := in.score(donor, tNew)
					if !ok {
						continue
					}
					gain := scMove + scNew - oldDonor
					if gain <= bestGain {
						continue
					}
					if in.poolCapped() {
						// Filling an empty slot adds one selected task, so the
						// new task's pool must have free capacity even when it
						// shares the pool with the moved task.
						pNew := in.pool(tNew)
						if pNew >= 0 && pNew < len(in.PoolCapacity) && poolUsed[pNew] >= in.PoolCapacity[pNew] {
							continue
						}
					}
					if conflictsSelected(tNew, tMoved) {
						continue
					}
					bestGain = gain
					bestDonor, bestMovedTask, bestNewTask = donor, tMoved, tNew
				}
			}
			if bestDonor >= 0 {
				slotTask[s] = bestMovedTask
				slotTask[bestDonor] = bestNewTask
				taskUsed[bestNewTask] = true
				if in.poolCapped() {
					pNew, pOld := in.pool(bestNewTask), in.pool(bestMovedTask)
					if pNew != pOld {
						if pOld >= 0 && pOld < len(poolUsed) {
							poolUsed[pOld]--
						}
						if pNew >= 0 && pNew < len(poolUsed) {
							poolUsed[pNew]++
						}
					}
				}
				total += bestGain
				res.Swaps++
				improved = true
			}
		}

		// 2b. Replacements: for every slot (including empty ones) find the best
		// unassigned task that is eligible, respects pool capacity and does not
		// conflict with other selected tasks.
		for s := 0; s < in.Sessions; s++ {
			oldTask := slotTask[s]
			oldScore := 0.0
			if oldTask >= 0 {
				oldScore, _ = in.score(s, oldTask)
			}
			bestT, bestScore := -1, oldScore+eps
			for t := 0; t < in.Tasks; t++ {
				if t == oldTask || taskUsed[t] {
					continue
				}
				sc, ok := in.score(s, t)
				if !ok || sc <= bestScore {
					continue
				}
				if in.poolCapped() {
					pNew := in.pool(t)
					pOld := in.pool(oldTask)
					if oldTask < 0 || pNew != pOld {
						if pNew >= 0 && pNew < len(in.PoolCapacity) && poolUsed[pNew] >= in.PoolCapacity[pNew] {
							continue
						}
					}
				}
				if conflictsSelected(t, oldTask) {
					continue
				}
				bestT, bestScore = t, sc
			}
			if bestT < 0 {
				continue
			}
			if oldTask >= 0 {
				taskUsed[oldTask] = false
				if in.poolCapped() {
					if p := in.pool(oldTask); p >= 0 && p < len(poolUsed) {
						poolUsed[p]--
					}
				}
			}
			slotTask[s] = bestT
			taskUsed[bestT] = true
			if in.poolCapped() {
				if p := in.pool(bestT); p >= 0 && p < len(poolUsed) {
					poolUsed[p]++
				}
			}
			total += bestScore - oldScore
			res.Replacements++
			improved = true
		}

		if !improved {
			break
		}
		res.Passes = pass + 1
	}

	for s, t := range slotTask {
		if t < 0 {
			continue
		}
		sc, _ := in.score(s, t)
		res.Assignments = append(res.Assignments, Assignment{Session: s, Task: t, Score: sc})
	}
	res.OptimizedScore = total
	return res
}
