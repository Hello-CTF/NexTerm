package guard

import (
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"strings"
)

type gnuLongOption struct {
	name          string
	takesValue    bool
	optionalValue bool
}

func resolveGNULongOption(arg string, known []gnuLongOption) (option gnuLongOption, value string, attached, ok bool) {
	if !strings.HasPrefix(arg, "--") || arg == "--" {
		return gnuLongOption{}, "", false, false
	}
	name, value, attached := strings.Cut(arg[2:], "=")
	for _, candidate := range known {
		if candidate.name == name {
			return candidate, value, attached, true
		}
	}
	var matched *gnuLongOption
	ambiguous := false
	for index := range known {
		if strings.HasPrefix(known[index].name, name) {
			if matched != nil {
				ambiguous = true
			}
			matched = &known[index]
		}
	}
	if matched == nil || ambiguous {
		return gnuLongOption{}, "", false, false
	}
	return *matched, value, attached, true
}

var envLongOptions = []gnuLongOption{
	{name: "ignore-environment"},
	{name: "null"},
	{name: "unset", takesValue: true},
	{name: "chdir", takesValue: true},
	{name: "argv0", takesValue: true},
	{name: "split-string", takesValue: true},
	{name: "block-signal", optionalValue: true},
	{name: "default-signal", optionalValue: true},
	{name: "ignore-signal", optionalValue: true},
	{name: "list-signal-handling"},
	{name: "debug"},
	{name: "help"},
	{name: "version"},
}

var sortLongOptions = []gnuLongOption{
	{name: "ignore-leading-blanks"},
	{name: "dictionary-order"},
	{name: "ignore-case"},
	{name: "ignore-nonprinting"},
	{name: "merge"},
	{name: "month-sort"},
	{name: "numeric-sort"},
	{name: "general-numeric-sort"},
	{name: "human-numeric-sort"},
	{name: "version-sort"},
	{name: "natural-sort"},
	{name: "reverse"},
	{name: "sort", takesValue: true},
	{name: "random-sort"},
	{name: "random-source", takesValue: true},
	{name: "key", takesValue: true},
	{name: "field-separator", takesValue: true},
	{name: "temporary-directory", takesValue: true},
	{name: "buffer-size", takesValue: true},
	{name: "batch-size", takesValue: true},
	{name: "compress-program", takesValue: true},
	{name: "parallel", takesValue: true},
	{name: "files0-from", takesValue: true},
	{name: "output", takesValue: true},
	{name: "check", optionalValue: true},
	{name: "quiet"},
	{name: "silent"},
	{name: "stable"},
	{name: "unique"},
	{name: "zero-terminated"},
	{name: "debug"},
	{name: "help"},
	{name: "version"},
}

var suLongOptions = []gnuLongOption{
	{name: "command", takesValue: true},
	{name: "session-command", takesValue: true},
	{name: "login"},
	{name: "preserve-environment"},
	{name: "shell", takesValue: true},
	{name: "group", takesValue: true},
	{name: "supp-group", takesValue: true},
	{name: "whitelist-environment", takesValue: true},
	{name: "help"},
	{name: "version"},
}

var sudoLongOptions = []gnuLongOption{
	{name: "edit"},
	{name: "login"},
	{name: "non-interactive"},
	{name: "set-home"},
	{name: "preserve-env", optionalValue: true},
	{name: "shell"},
	{name: "background"},
	{name: "askpass"},
	{name: "stdin"},
	{name: "validate"},
	{name: "kill"},
	{name: "list"},
	{name: "reset-timestamp"},
	{name: "preserve-group-vector"},
	{name: "help"},
	{name: "version"},
	{name: "user", takesValue: true},
	{name: "group", takesValue: true},
	{name: "host", takesValue: true},
	{name: "prompt", takesValue: true},
	{name: "chdir", takesValue: true},
	{name: "command-timeout", takesValue: true},
	{name: "type", takesValue: true},
	{name: "role", takesValue: true},
	{name: "close-from", takesValue: true},
}

var systemctlLongOptions = []gnuLongOption{
	{name: "host", takesValue: true},
	{name: "machine", takesValue: true},
	{name: "type", takesValue: true},
	{name: "output", takesValue: true},
	{name: "job-mode", takesValue: true},
	{name: "root", takesValue: true},
	{name: "image", takesValue: true},
	{name: "image-policy", takesValue: true},
	{name: "state", takesValue: true},
	{name: "preset-mode", takesValue: true},
	{name: "kill-who", takesValue: true},
	{name: "signal", takesValue: true},
	{name: "lines", takesValue: true},
	{name: "user"},
	{name: "system"},
	{name: "global"},
	{name: "no-block"},
	{name: "wait"},
	{name: "quiet"},
	{name: "failed"},
	{name: "plain"},
	{name: "all"},
	{name: "full"},
	{name: "recursive"},
	{name: "no-legend"},
	{name: "no-pager"},
	{name: "show-transaction"},
	{name: "dry-run"},
	{name: "help"},
	{name: "version"},
}

var kubectlExecLongOptions = []gnuLongOption{
	{name: "container", takesValue: true},
	{name: "namespace", takesValue: true},
	{name: "context", takesValue: true},
	{name: "kubeconfig", takesValue: true},
	{name: "pod-running-timeout", takesValue: true},
	{name: "stdin"},
	{name: "tty"},
	{name: "quiet"},
}

const sudoValueShorts = "ughpaCDTtUGR"

func quoteShellToken(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func shortOptionValue(arg string, option byte) (string, bool) {
	if !strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--") {
		return "", false
	}
	for index := 1; index < len(arg); index++ {
		if arg[index] == option {
			return arg[index+1:], true
		}
	}
	return "", false
}

func classifyStateChangingBuiltins(name string, args []string) (Ruling, bool) {
	switch name {
	case "sort":
		for i := 0; i < len(args); i++ {
			arg := args[i]
			if arg == "--" {
				break
			}
			if strings.HasPrefix(arg, "--") {
				option, _, attached, ok := resolveGNULongOption(arg, sortLongOptions)
				if !ok {
					return Indeterminate(msg.T("sort contains unrecognized long options")), true
				}
				switch option.name {
				case "output":
					return Confirm(KindWriteFS, msg.T("sort writes output to a file")), true
				case "compress-program":
					return Dangerous(msg.T("sort calls an external program whose content cannot be verified")), true
				}
				if option.takesValue && !attached && !option.optionalValue {
					i++
				}
				continue
			}
			if value, ok := shortOptionValue(arg, 'o'); ok && value != "-" {
				return Confirm(KindWriteFS, msg.T("sort writes output to a file")), true
			}
		}
		return Allow(), true
	case "xxd":
		positional := 0
		skipValue := false
		for _, arg := range args {
			if skipValue {
				skipValue = false
				continue
			}
			if arg == "-r" || arg == "-revert" || arg == "--revert" {
				return Confirm(KindWriteFS, msg.T("xxd reverse conversion writes an output file")), true
			}
			switch arg {
			case "-c", "-g", "-l", "-s":
				skipValue = true
				continue
			}
			if !strings.HasPrefix(arg, "-") {
				positional++
			}
		}
		if positional > 1 {
			return Confirm(KindWriteFS, msg.T("xxd specifies an output file")), true
		}
		return Allow(), true
	case "hostname":
		for _, arg := range args {
			if !hostnameQueryOptions[arg] {
				return Confirm(KindService, msg.T("Host name change")), true
			}
		}
		return Allow(), true
	case "hostnamectl":
		if len(args) == 0 || len(args) == 1 && args[0] == "status" {
			return Allow(), true
		}
		return Confirm(KindService, msg.T("Host name or system information change")), true
	case "date":
		skipNext := false
		for i, arg := range args {
			if skipNext {
				skipNext = false
				continue
			}
			if arg == "-d" || arg == "--date" || arg == "-r" || arg == "--reference" {
				skipNext = true
				continue
			}
			if arg == "-s" || strings.HasPrefix(arg, "--set") {
				return Confirm(KindService, msg.T("System time changes")), true
			}
			if !strings.HasPrefix(arg, "-") || i > 0 && (args[i-1] == "-d" || args[i-1] == "--date") {
				return Confirm(KindService, msg.T("System time changes")), true
			}
		}
		return Allow(), true
	case "journalctl":
		for _, arg := range args {
			if arg == "--rotate" || strings.HasPrefix(arg, "--vacuum-") {
				return Confirm(KindService, msg.T("Log cleanup or rotation")), true
			}
		}
		return Allow(), true
	case "dmesg":
		if containsAnyFold(args, "-c", "-C", "--clear") {
			return Confirm(KindService, msg.T("Kernel log clearing")), true
		}
		return Allow(), true
	case "ip":
		for _, arg := range args {
			switch strings.ToLower(arg) {
			case "add", "del", "delete", "set", "change", "replace", "save", "restore", "exec":
				return Confirm(KindService, msg.T("Network configuration or network namespace execution")), true
			}
		}
		return Allow(), true
	case "ifconfig":
		if len(args) > 1 {
			return Confirm(KindService, msg.T("Network interface configuration changes")), true
		}
		return Allow(), true
	case "route":
		if containsAnyFold(args, "add", "del", "delete", "change") {
			return Confirm(KindService, msg.T("Routing configuration changes")), true
		}
		return Allow(), true
	case "arp":
		if containsAnyFold(args, "-d", "-s", "-f", "--delete", "--set") {
			return Confirm(KindService, msg.T("ARP configuration change")), true
		}
		return Allow(), true
	default:
		return Ruling{}, false
	}
}

// hostnameQueryOptions only print names or addresses; any other argument sets the host name.
var hostnameQueryOptions = map[string]bool{
	"-a": true, "--alias": true, "-A": true, "--all-fqdns": true, "-d": true, "--domain": true,
	"-f": true, "--fqdn": true, "--long": true, "-i": true, "--ip-address": true, "-I": true,
	"--all-ip-addresses": true, "-s": true, "--short": true, "-y": true, "--yp": true, "--nis": true,
}
