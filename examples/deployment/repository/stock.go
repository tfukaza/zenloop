package stock

// Available returns the number of unreserved units, clamped to zero.
// Quantity and reserved are nonnegative inventory counts.
func Available(quantity, reserved int) int {
	return max(quantity-reserved, 0)
}
