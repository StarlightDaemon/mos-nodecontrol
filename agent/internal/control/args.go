package control

import "errors"

func Parse(args []string) (*Command, error) {
	if len(args) < 3 {
		return nil, errors.New("invalid control arguments")
	}
	q := Command{Node: args[1], Operation: args[2]}
	switch q.Operation {
	case "start", "stop", "restart":
		if len(args) != 6 {
			return nil, errors.New("invalid control arguments")
		}
		q.Kind, q.Name, q.Key = args[3], args[4], args[5]
	case "resume-move":
		if len(args) != 7 || !id(args[5]) {
			return nil, errors.New("resume-move needs the workload, destination, recorded transaction and a new request ID")
		}
		q.Workload, q.Destination, q.Transaction, q.Key = args[3], args[4], args[5], args[6]
	case "move", "preview":
		if len(args) != 6 {
			return nil, errors.New("invalid control arguments")
		}
		q.Workload, q.Destination, q.Key = args[3], args[4], args[5]
	case "evacuate":
		if len(args) != 5 {
			return nil, errors.New("invalid control arguments")
		}
		q.Destination, q.Key = args[3], args[4]
	case "maintenance-on", "maintenance-off":
		if len(args) != 4 {
			return nil, errors.New("invalid control arguments")
		}
		q.Key = args[3]
	case "detail", "cancel":
		if len(args) != 4 {
			return nil, errors.New("invalid control arguments")
		}
		q.Name = args[3]
	case "status", "history":
		if len(args) != 3 {
			return nil, errors.New("invalid control arguments")
		}
	default:
		return nil, errors.New("invalid control arguments")
	}
	return &q, nil
}
