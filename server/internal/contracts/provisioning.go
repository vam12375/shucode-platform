package contracts

const ProvisioningVersionQuery = "provisioningVersion"

func ParseProvisioningVersion(values []string) (int, bool) {
	if len(values) == 0 {
		return 1, true
	}
	if len(values) == 1 {
		switch values[0] {
		case "1":
			return 1, true
		case "3":
			return 3, true
		}
	}
	return 0, false
}
