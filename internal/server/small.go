package server

import (
	"os"
	"strings"
)

// smallMachine is whether this machine is a Raspberry Pi, as its device
// tree says. Pis keep their files but take no mail: mail would keep them
// busy, and they are the group's weakest machines.
var smallMachine = isRaspberryPi(readModel())

func readModel() string {
	data, _ := os.ReadFile("/proc/device-tree/model")
	return string(data)
}

func isRaspberryPi(model string) bool { return strings.Contains(model, "Raspberry Pi") }
