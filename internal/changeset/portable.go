package changeset

// PortableChange replaces [From, To) in the original UTF-16 document.
type PortableChange struct {
	From   int    `json:"from"`
	To     int    `json:"to"`
	Insert string `json:"insert"`
}
