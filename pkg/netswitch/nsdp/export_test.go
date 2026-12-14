package nsdp

// DecodeDevice exposes Device.decode for testing.
func DecodeDevice(records []Record) (Device, error) {
	var device Device

	err := device.decode(records)

	return device, err
}

// ResultError exposes resultError for testing.
func ResultError(result uint16) error {
	return resultError(result)
}
