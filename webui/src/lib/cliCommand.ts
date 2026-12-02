import type { Pb } from '$lib/grpc';
import { parsePeerRoutesParam, type CommandValue } from '$lib/stores/query';

/** Shell-quotes s with single quotes when it contains spaces or shell metacharacters. */
export function quoteShellArg(s: string): string {
	if (s === '') return "''";
	if (/^[a-zA-Z0-9._:/@%+=,-]+$/.test(s)) return s;
	return "'" + s.replace(/'/g, "'\\''") + "'";
}

/** Builds an equivalent `lg-cli` command line for the current WebUI selection. */
export function buildCliCommand(opts: {
	instanceUrl: string;
	routers: Pb.Router[];
	command: CommandValue | '';
	parameter: string;
}): string {
	const instance = quoteShellArg(opts.instanceUrl.trim() || 'http://localhost:8080');
	const routerArg =
		opts.routers.length === 0
			? '<router>'
			: quoteShellArg(opts.routers.map((r) => r.name || r.id.toString()).join(','));

	const param = opts.parameter.trim();
	const paramOrPlaceholder = (ph: string) => (param ? quoteShellArg(param) : ph);

	switch (opts.command) {
		case 'ping':
			return `lg-cli ping ${instance} ${routerArg} ${paramOrPlaceholder('<target>')}`;
		case 'traceroute':
			return `lg-cli traceroute ${instance} ${routerArg} ${paramOrPlaceholder('<target>')}`;
		case 'bgp_summary':
			return `lg-cli bgp summary ${instance} ${routerArg}`;
		case 'bgp_route':
			return `lg-cli bgp route ${instance} ${routerArg} ${paramOrPlaceholder('<prefix>')}`;
		case 'bgp_community':
			return `lg-cli bgp community ${instance} ${routerArg} ${paramOrPlaceholder('<community>')}`;
		case 'bgp_aspath_regex':
			return `lg-cli bgp aspath ${instance} ${routerArg} ${paramOrPlaceholder('<regex>')}`;
		case 'bgp_peer_routes': {
			const parsed = parsePeerRoutesParam(param);
			const peerArg = parsed.peerIp
				? quoteShellArg(parsed.peerIp)
				: parsed.peerName
					? "''"
					: '<peer_ip>';
			const parts = [
				'lg-cli',
				'bgp',
				'peer-routes',
				instance,
				routerArg,
				peerArg,
				`--type=${parsed.queryType}`
			];
			if (parsed.peerName) {
				parts.push(`--name=${quoteShellArg(parsed.peerName)}`);
			}
			return parts.join(' ');
		}
		default:
			return `lg-cli routers ${instance}`;
	}
}
