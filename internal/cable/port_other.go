//go:build !windows && !linux && !darwin

package cable

func findPorts(Device) ([]string, error) { return nil, ErrNoPort }

func openPort(string) (Port, error) { return nil, ErrNoPort }
