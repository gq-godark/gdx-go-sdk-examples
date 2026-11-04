// Shared checks for the trader samples.
// After cancel, the sample's own order id must be absent from the open-order list.
package tradesafety

import "fmt"

// RequireAbsent returns an error when ownID is still in openIDs.
func RequireAbsent(openIDs []string, ownID string) error {
	for _, id := range openIDs {
		if id == ownID {
			return fmt.Errorf("order still open: %s", ownID)
		}
	}
	return nil
}
