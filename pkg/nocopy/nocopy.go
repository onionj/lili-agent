package nocopy

// NoCopy may be embedded into structs which must not be copied
// after the first use. See https://golang.org/issues/8005 for details.
type NoCopy struct {
}

func (*NoCopy) Lock()   {}
func (*NoCopy) Unlock() {}
