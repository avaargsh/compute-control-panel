package gpuobservation

import (
	"errors"
	"strings"
)

// ParseMetaXDeviceBindings decodes operator-maintained BDF,function,UUID
// tuples separated by whitespace. '-' explicitly denotes an absent PF UUID.
// Never derive this independent expected set from the current observation.
func ParseMetaXDeviceBindings(raw string) ([]MetaXDeviceBinding, error) {
	invalid := errors.New("invalid independent MetaX binding configuration")
	if len(raw) == 0 || len(raw) > maxOutputBytes {
		return nil, invalid
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 || len(fields) > maxDevices {
		return nil, invalid
	}
	bindings := make([]MetaXDeviceBinding, 0, len(fields))
	for _, field := range fields {
		parts := strings.Split(field, ",")
		if len(parts) != 3 || parts[2] == "" {
			return nil, invalid
		}
		uuid := parts[2]
		if uuid == "-" {
			uuid = ""
		}
		bindings = append(bindings, MetaXDeviceBinding{PCIBDF: parts[0], Function: parts[1], UUID: uuid})
	}
	if _, err := expectedMetaXBindings(bindings); err != nil {
		return nil, invalid
	}
	return bindings, nil
}
