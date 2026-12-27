package domain

// Lock keys are exact resource keys or prefix keys ending with "/".
// Two keys conflict when equal or one prefix contains the other.
func LockKeysOverlap(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if len(a) > 0 && a[len(a)-1] == '/' && len(b) >= len(a) && b[:len(a)] == a {
		return true
	}
	if len(b) > 0 && b[len(b)-1] == '/' && len(a) >= len(b) && a[:len(b)] == b {
		return true
	}
	return false
}

func WriteScopeConflicts(writeScope []string, activeLockKeys []string) bool {
	if len(writeScope) == 0 {
		return false
	}
	for _, scope := range writeScope {
		for _, active := range activeLockKeys {
			if LockKeysOverlap(scope, active) {
				return true
			}
		}
	}
	return false
}

func ScopeCoversRef(scope, ref string) bool {
	return LockKeysOverlap(scope, ref)
}
