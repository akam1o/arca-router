package device

// HardwareConfig represents the hardware.yaml configuration
type HardwareConfig struct {
	Interfaces []PhysicalInterface `yaml:"interfaces" json:"interfaces"`
}

// PhysicalInterface represents a physical NIC configuration
type PhysicalInterface struct {
	// Name is the logical interface name (e.g., "ge-0/0/0")
	Name string `yaml:"name" json:"name"`

	// PCI is the PCI address (e.g., "0000:03:00.0")
	PCI string `yaml:"pci" json:"pci"`

	// Driver is the driver type: "avf", "rdma", or "af_packet"
	Driver string `yaml:"driver" json:"driver"`

	// QDisc routes AF_PACKET transmissions through the Linux scheduler.
	QDisc bool `yaml:"qdisc,omitempty" json:"qdisc,omitempty"`

	// Description is a human-readable description
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// Validate checks if the physical interface configuration is valid
func (p *PhysicalInterface) Validate() error {
	if p.Name == "" {
		return &ValidationError{Field: "name", Message: "interface name cannot be empty"}
	}
	if p.PCI == "" {
		return &ValidationError{Field: "pci", Message: "PCI address cannot be empty"}
	}
	if p.Driver == "" {
		return &ValidationError{Field: "driver", Message: "driver type cannot be empty"}
	}

	// Validate driver type
	validDrivers := map[string]bool{
		"avf":  true,
		"rdma": true,
		// af_packet attaches to the kernel netdev of the PCI device, so it works
		// with NICs VPP has no native driver for, such as virtio NICs in VMs.
		"af_packet": true,
	}
	if !validDrivers[p.Driver] {
		return &ValidationError{
			Field:   "driver",
			Message: "driver must be one of: avf, rdma, af_packet",
		}
	}

	if p.QDisc && p.Driver != "af_packet" {
		return &ValidationError{Field: "qdisc", Message: "requires af_packet"}
	}
	return nil
}

// ValidationError represents a validation error
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	return e.Field + ": " + e.Message
}
