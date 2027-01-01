package firstrun

// NodeAddState says whether the launcher can add node to the project
// Dockerfile and where the question about it stands.
type NodeAddState int

const (
	// NodeAddUserAdds means the launcher cannot create the project Dockerfile.
	NodeAddUserAdds NodeAddState = iota
	// NodeAddAsksNext means the launcher can create it and has not asked yet.
	NodeAddAsksNext
	// NodeAddAgreed means the user agreed that the launcher writes it.
	NodeAddAgreed
	// NodeAddDeclined means the user declined adding node, so what needs it is
	// left out.
	NodeAddDeclined
)
