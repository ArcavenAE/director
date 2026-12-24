package main

// seatStateDir is where this seat's own records are written: its drain stamp,
// its drain log and its handled ledger.
func seatStateDir() (string, error) {
	return stateDir()
}
