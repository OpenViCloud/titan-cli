package network

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/OpenViCloud/titan-cli/api"
	"github.com/OpenViCloud/titan-cli/command"
	"github.com/OpenViCloud/titan-cli/output"
	"github.com/OpenViCloud/titan-cli/wait"
)

// newRule is `network rule`. A rule allows some traffic; what no rule allows follows the network's default policy
// (titan-ops features/network/design.md#firewall-default-policy). A rule has no name, so it is picked by id.
func newRule(deps *command.Deps) *cobra.Command {
	rule := &cobra.Command{
		Use:   "rule",
		Short: "The firewall rules of a network: the traffic allowed in and out",
	}
	rule.AddCommand(newRuleList(deps), newRuleAdd(deps), newRuleDelete(deps))
	return rule
}

func newRuleList(deps *command.Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "list <network name or id>",
		Short: "List the firewall rules of a network",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			network, err := Resolve(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			rules, err := listRules(cmd.Context(), client, *network.Id)
			if err != nil {
				return err
			}
			rows := [][]string{}
			for _, rule := range rules {
				rows = append(rows, []string{output.Text(rule.Id), output.Text(rule.Direction), output.Text(rule.Protocol),
					ports(rule), output.Text(rule.Cidr), output.Word(rule.Status)})
			}
			return deps.Printer.Table([]string{"ID", "DIRECTION", "PROTOCOL", "PORTS", "CIDR", "STATUS"}, rows, rules)
		},
	}
}

// ports is one port, a range first-last, or "-" for a rule without ports (ICMP, All).
func ports(rule api.FirewallRuleQueryResult) string {
	if rule.StartPort == nil {
		return "-"
	}
	if rule.EndPort == nil || *rule.EndPort == *rule.StartPort {
		return strconv.Itoa(int(*rule.StartPort))
	}
	return fmt.Sprintf("%d-%d", *rule.StartPort, *rule.EndPort)
}

func newRuleAdd(deps *command.Deps) *cobra.Command {
	var direction, protocol, port, cidr string
	var flags waitFlags
	add := &cobra.Command{
		Use:   "add <network name or id> --direction ingress|egress --protocol tcp|udp|icmp|all [--port <port>|<first>-<last>] --cidr <range>",
		Short: "Allow some traffic in or out of a network",
		Long: "Allow some traffic in or out of a network. TCP and UDP need --port; ICMP and All take no port. For example,\n" +
			"to let SSH in from anywhere over IPv6:\n" +
			"  openvicloud network rule add <network> --direction ingress --protocol tcp --port 22 --cidr ::/0",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			body, err := ruleBody(direction, protocol, port, cidr)
			if err != nil {
				return err
			}
			client, err := deps.Client(ctx)
			if err != nil {
				return err
			}
			network, err := Resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			params := &api.TitanInfrastructureEndpointsNetworkCreateFirewallRuleEndpointParams{IdempotencyKey: command.NewIdempotencyKey()}
			var created *api.CreateFirewallRuleCommandResult
			err = command.SendAgainWhileLost(deps.Clock, http.StatusCreated, func() (*http.Response, []byte, error) {
				response, err := client.TitanInfrastructureEndpointsNetworkCreateFirewallRuleEndpointWithResponse(ctx, *network.Id, params, body)
				if err != nil {
					return nil, nil, err
				}
				created = response.JSON201
				return response.HTTPResponse, response.Body, nil
			})
			if err != nil {
				return err
			}
			id := *created.RuleId
			networkName := output.Text(network.Name)
			if !flags.wait {
				deps.Printer.Message("Adding a firewall rule to network %s.", networkName)
				return deps.Printer.Object([]output.Field{{Name: "ID", Value: id}}, created)
			}
			deps.Printer.Message("Adding a firewall rule to network %s, waiting until it is enabled...", networkName)
			rule, err := waitUntilEnabled(ctx, deps, client, *network.Id, id, networkName, flags.timeout)
			if err != nil {
				return err
			}
			return printRule(deps, rule)
		},
	}
	add.Flags().StringVar(&direction, "direction", "", "ingress (coming in) or egress (going out)")
	add.Flags().StringVar(&protocol, "protocol", "", "tcp, udp, icmp or all")
	add.Flags().StringVar(&port, "port", "", "a port such as 22, or a range such as 1000-2000; only with tcp and udp")
	add.Flags().StringVar(&cidr, "cidr", "", "the addresses the rule applies to, such as ::/0 or 0.0.0.0/0")
	for _, name := range []string{"direction", "protocol", "cidr"} {
		add.MarkFlagRequired(name)
	}
	flags.add(add)
	return add
}

// ruleBody checks the flags of `rule add` before any request and turns them into the API's words: Ingress or Egress,
// TCP, UDP, ICMP or All, and a port range whose two ends are the same number for one port.
func ruleBody(direction string, protocol string, port string, cidr string) (api.CreateFirewallRuleRequest, error) {
	body := api.CreateFirewallRuleRequest{Cidr: cidr}
	switch strings.ToLower(direction) {
	case "ingress":
		body.Direction = "Ingress"
	case "egress":
		body.Direction = "Egress"
	default:
		return body, fmt.Errorf("--direction %q: want ingress or egress", direction)
	}
	needsPort := false
	switch strings.ToLower(protocol) {
	case "tcp":
		body.Protocol = "TCP"
		needsPort = true
	case "udp":
		body.Protocol = "UDP"
		needsPort = true
	case "icmp":
		body.Protocol = "ICMP"
	case "all":
		body.Protocol = "All"
	default:
		return body, fmt.Errorf("--protocol %q: want tcp, udp, icmp or all", protocol)
	}
	if needsPort && port == "" {
		return body, fmt.Errorf("--protocol %s needs --port, such as 22 or 1000-2000", strings.ToLower(protocol))
	}
	if !needsPort && port != "" {
		return body, fmt.Errorf("--protocol %s takes no --port", strings.ToLower(protocol))
	}
	if port == "" {
		return body, nil
	}
	first, last, err := parsePorts(port)
	if err != nil {
		return body, err
	}
	body.StartPort = &first
	body.EndPort = &last
	return body, nil
}

func parsePorts(text string) (int32, int32, error) {
	firstText, lastText, isRange := strings.Cut(text, "-")
	if !isRange {
		lastText = firstText
	}
	first, err := parsePort(text, firstText)
	if err != nil {
		return 0, 0, err
	}
	last, err := parsePort(text, lastText)
	if err != nil {
		return 0, 0, err
	}
	if first > last {
		return 0, 0, fmt.Errorf("--port %s: the first port is above the last", text)
	}
	return first, last, nil
}

func parsePort(whole string, text string) (int32, error) {
	number, err := strconv.Atoi(text)
	if err != nil {
		return 0, fmt.Errorf("--port %q: want a port such as 22 or a range such as 1000-2000", whole)
	}
	if number < 1 || number > 65535 {
		return 0, fmt.Errorf("--port %s: a port is 1 to 65535", whole)
	}
	return int32(number), nil
}

func newRuleDelete(deps *command.Deps) *cobra.Command {
	var yes bool
	remove := &cobra.Command{
		Use:   "delete <network name or id> <rule id>",
		Short: "Delete a firewall rule (see the ids with `network rule list`)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := deps.Client(cmd.Context())
			if err != nil {
				return err
			}
			network, err := Resolve(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			networkName := output.Text(network.Name)
			ruleId := args[1]
			if !yes && !deps.Confirm(fmt.Sprintf("Delete firewall rule %s of network %s?", ruleId, networkName)) {
				return fmt.Errorf("the firewall rule was not deleted")
			}
			response, err := client.TitanInfrastructureEndpointsNetworkDeleteFirewallRuleEndpointWithResponse(cmd.Context(), *network.Id, ruleId)
			if err != nil {
				return err
			}
			if response.StatusCode() != http.StatusNoContent {
				return output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
			}
			deps.Printer.Message("Request to delete firewall rule %s of network %s sent.", ruleId, networkName)
			return nil
		},
	}
	remove.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return remove
}

// waitUntilEnabled reads the rules of the network until the new one is settled: enabled is done; a failure reason
// (a new rule carries none until its create gives up), another Incus word, NotFound, Failed, Deleting, Deleted, or the
// rule missing from the list, is a failure. Creating, Unknown and a word the CLI does not know are waited out. The API
// has no route for one rule, so each read lists them all.
func waitUntilEnabled(ctx context.Context, deps *command.Deps, client *api.ClientWithResponses, networkId string, ruleId string, networkName string, timeout time.Duration) (*api.FirewallRuleQueryResult, error) {
	var last *api.FirewallRuleQueryResult
	err := wait.Until(ctx, deps.Clock, timeout, pollInterval, func(ctx context.Context) (bool, error) {
		rules, err := listRules(ctx, client, networkId)
		if err != nil {
			return false, err
		}
		last = nil
		for i := range rules {
			if rules[i].Id != nil && *rules[i].Id == ruleId {
				last = &rules[i]
			}
		}
		if last == nil || last.RequestFailureReason != nil {
			return true, nil
		}
		if last.Status == nil {
			return false, nil
		}
		switch *last.Status {
		case api.FirewallRuleStatusEnabled, api.FirewallRuleStatusDisabled, api.FirewallRuleStatusLogged, api.FirewallRuleStatusNotFound,
			api.FirewallRuleStatusFailed, api.FirewallRuleStatusDeleting, api.FirewallRuleStatusDeleted:
			return true, nil
		}
		return false, nil
	})
	if errors.Is(err, wait.ErrTimeout) {
		return nil, fmt.Errorf("firewall rule %s is still %s after %s, check it with `openvicloud network rule list %s`",
			ruleId, output.Word(last.Status), timeout, networkName)
	}
	if err != nil {
		return nil, err
	}
	if last == nil {
		return nil, fmt.Errorf("firewall rule %s is no longer listed on network %s", ruleId, networkName)
	}
	if last.RequestFailureReason != nil {
		return nil, fmt.Errorf("the request for firewall rule %s failed: %s", ruleId, *last.RequestFailureReason)
	}
	if *last.Status == api.FirewallRuleStatusEnabled {
		return last, nil
	}
	return nil, fmt.Errorf("firewall rule %s is %s, not enabled: the request did not complete", ruleId, output.Word(last.Status))
}

func listRules(ctx context.Context, client *api.ClientWithResponses, networkId string) ([]api.FirewallRuleQueryResult, error) {
	response, err := client.TitanInfrastructureEndpointsNetworkListFirewallRulesEndpointWithResponse(ctx, networkId)
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil {
		return nil, output.Explain(api.ProblemOf(response.HTTPResponse, response.Body))
	}
	return *response.JSON200, nil
}

func printRule(deps *command.Deps, rule *api.FirewallRuleQueryResult) error {
	fields := []output.Field{
		{Name: "ID", Value: output.Text(rule.Id)},
		{Name: "Direction", Value: output.Text(rule.Direction)},
		{Name: "Protocol", Value: output.Text(rule.Protocol)},
		{Name: "Ports", Value: ports(*rule)},
		{Name: "CIDR", Value: output.Text(rule.Cidr)},
		{Name: "Status", Value: output.Word(rule.Status)},
	}
	return deps.Printer.Object(fields, rule)
}
