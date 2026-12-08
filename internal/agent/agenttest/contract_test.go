package agenttest_test

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/CagoDev/cago/internal/agent"
	"github.com/CagoDev/cago/internal/agent/agenttest"
)

// contractConfig returns a contract configuration for stand-ins made from
// cfg.
func contractConfig(k keys, cfg agenttest.Config) agenttest.ContractConfig {
	return agenttest.ContractConfig{
		New: func(*testing.T) agent.Machine { return agenttest.New(cfg) },
		NewFailing: func(*testing.T) agent.Machine {
			failing := cfg
			failing.StartError = errors.New("injected start failure")
			return agenttest.New(failing)
		},
		Crash: func(_ *testing.T, m agent.Machine) {
			m.(*agenttest.Machine).Crash(errors.New("killed"))
		},
		UserKey: k.user,
		HostKey: k.hostPub,
	}
}

func TestStandInMeetsTheContract(t *testing.T) {
	k := newKeys(t)
	agenttest.RunMachineContract(t, contractConfig(k, k.config()))
}

func TestStandInMeetsTheContractLikeARealGuest(t *testing.T) {
	k := newKeys(t)
	cfg := k.config()
	cfg.BootDelay = 20 * time.Second
	cfg.CloudInitDelay = 40 * time.Second
	cfg.ShutdownDelay = 3 * time.Second
	cfg.CloudInitResult = agenttest.CloudInitDegraded
	contract := contractConfig(k, cfg)
	contract.Timeout = 2 * time.Minute
	contract.Bubble = synctest.Test
	agenttest.RunMachineContract(t, contract)
}
