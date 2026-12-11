package cases

// Status is the lifecycle state of a case.
type Status string

// Case statuses.
const (
	StatusReceived    Status = "received"
	StatusClassified  Status = "classified"
	StatusAutoReplied Status = "auto_replied"
	StatusRouted      Status = "routed"
	StatusHumanQueue  Status = "human_queue"
	StatusResolved    Status = "resolved"
)

var transitions = map[Status][]Status{
	StatusReceived:    {StatusClassified, StatusHumanQueue}, // human_queue: AI failure fallback
	StatusClassified:  {StatusAutoReplied, StatusRouted, StatusHumanQueue},
	StatusAutoReplied: {StatusResolved},
	StatusRouted:      {StatusResolved},
	StatusHumanQueue:  {StatusResolved},
	StatusResolved:    nil,
}

// Valid reports whether s is a known status.
func (s Status) Valid() bool {
	_, ok := transitions[s]
	return ok
}

// CanTransition reports whether a case may move from one status to another.
func CanTransition(from, to Status) bool {
	for _, t := range transitions[from] {
		if t == to {
			return true
		}
	}
	return false
}

// AllStatuses returns every known status in lifecycle order.
func AllStatuses() []Status {
	return []Status{StatusReceived, StatusClassified, StatusAutoReplied, StatusRouted, StatusHumanQueue, StatusResolved}
}
