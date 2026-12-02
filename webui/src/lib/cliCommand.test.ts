import { describe, expect, it } from 'vitest';
import { fromJson } from '@bufbuild/protobuf';
import * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';
import { buildCliCommand, quoteShellArg } from './cliCommand';

describe('cliCommand', () => {
	const r1 = fromJson(Pb.RouterSchema, { id: '1', name: 'ams-01' });
	const r2 = fromJson(Pb.RouterSchema, { id: '2', name: 'fra-01' });

	it('quotes shell metacharacters safely', () => {
		expect(quoteShellArg('1.1.1.1')).toBe('1.1.1.1');
		expect(quoteShellArg('^65000_ .* _65001$')).toBe("'^65000_ .* _65001$'");
		expect(quoteShellArg("a'b")).toBe("'a'\\''b'");
	});

	it('builds commands for single and multi-router selections', () => {
		expect(
			buildCliCommand({
				instanceUrl: 'https://lg.example.net',
				routers: [r1],
				command: 'ping',
				parameter: '1.1.1.1'
			})
		).toBe('lg-cli ping https://lg.example.net ams-01 1.1.1.1');

		expect(
			buildCliCommand({
				instanceUrl: 'https://lg.example.net',
				routers: [r1, r2],
				command: 'bgp_route',
				parameter: '8.8.8.0/24'
			})
		).toBe('lg-cli bgp route https://lg.example.net ams-01,fra-01 8.8.8.0/24');

		expect(
			buildCliCommand({
				instanceUrl: 'https://lg.example.net',
				routers: [r1],
				command: 'bgp_summary',
				parameter: ''
			})
		).toBe('lg-cli bgp summary https://lg.example.net ams-01');
	});

	it('builds bgp peer-routes with --type and optional --name', () => {
		expect(
			buildCliCommand({
				instanceUrl: 'https://lg.example.net',
				routers: [r1],
				command: 'bgp_peer_routes',
				parameter: '192.0.2.1 accepted peer_a'
			})
		).toBe(
			'lg-cli bgp peer-routes https://lg.example.net ams-01 192.0.2.1 --type=accepted --name=peer_a'
		);

		expect(
			buildCliCommand({
				instanceUrl: 'https://lg.example.net',
				routers: [r1],
				command: 'bgp_peer_routes',
				parameter: 'name=bird_peer rejected'
			})
		).toBe(
			"lg-cli bgp peer-routes https://lg.example.net ams-01 '' --type=rejected --name=bird_peer"
		);
	});
});
