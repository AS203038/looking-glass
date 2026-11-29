import { describe, expect, it } from 'vitest';
import { fromJson } from '@bufbuild/protobuf';
import * as Pb from '@as203038/lg-protobuf/lookingglass/v0/lookingglass_pb';
import {
	formatParsedAsAscii,
	formatParsedAsAsciiBlob,
	formatParsedAsJsonBlob
} from './formatAscii';

describe('formatAscii', () => {
	it('formats bgp_paths into classic looking-glass ASCII with attributes', () => {
		const data = fromJson(Pb.BGPPathsSchema, {
			paths: [
				{
					best: true,
					prefix: '1.1.1.0/24',
					nexthop: '192.0.2.1',
					med: 0,
					localPref: 100,
					asPath: [13335],
					origin: 'igp',
					communities: ['65000:100'],
					largeCommunities: ['203038:1:100'],
					peerAsn: 13335,
					peerIp: '192.0.2.1',
					ageSeconds: '90000'
				},
				{
					best: false,
					prefix: '2001:db8::/32',
					nexthop: '2001:db8::1',
					med: 10,
					localPref: 90,
					asPath: [64512, 13335],
					origin: 'incomplete'
				}
			]
		});

		const text = formatParsedAsAscii({ kind: 'bgp_paths', data });
		expect(text).toContain('Status codes: * valid, > best');
		expect(text).toContain('*> 1.1.1.0/24');
		expect(text).toContain('13335 i');
		expect(text).toContain('Communities: 65000:100');
		expect(text).toContain('Large: 203038:1:100');
		expect(text).toContain('Peer: AS13335 192.0.2.1');
		expect(text).toContain('*  2001:db8::/32');
		expect(text).toContain('64512 13335 ?');
		expect(text).toContain('2 path(s)');
	});

	it('formats bgp_summary with router header, peer state/pfx, and peer count', () => {
		const data = fromJson(Pb.BGPSummaryParsedSchema, {
			localAsn: 203038,
			routerId: '192.0.2.1',
			peers: [
				{
					peerIp: '192.0.2.2',
					peerAsn: 64512,
					addressFamily: 'ipv4-unicast',
					uptimeSeconds: '400000',
					state: 'established',
					prefixesReceived: '850420',
					prefixesSent: '12',
					description: 'Transit-A'
				},
				{
					peerIp: '192.0.2.3',
					peerAsn: 64513,
					state: 'active',
					stateDetail: 'no route'
				}
			]
		});

		const text = formatParsedAsAscii({ kind: 'bgp_summary', data });
		expect(text).toContain('BGP router identifier 192.0.2.1, local AS number 203038');
		expect(text).toContain('192.0.2.2');
		expect(text).toContain('850420');
		expect(text).toContain('Transit-A');
		expect(text).toContain('active (no route)');
		expect(text).toContain('2 peer(s)');
	});

	it('formats ping and traceroute payloads accurately', () => {
		const ping = fromJson(Pb.PingStatsSchema, {
			target: '1.1.1.1',
			source: '192.0.2.1',
			packetsSent: 5,
			packetsReceived: 5,
			lossPct: 0,
			rttMinMs: 1.1,
			rttAvgMs: 2.2,
			rttMaxMs: 3.3,
			rttMdevMs: 0.4
		});
		const pingText = formatParsedAsAscii({ kind: 'ping', data: ping });
		expect(pingText).toContain('PING 1.1.1.1 from 192.0.2.1');
		expect(pingText).toContain('5 sent, 5 received, 0% loss');
		expect(pingText).toContain('1.10 / 2.20 / 3.30 ms');

		const trace = fromJson(Pb.TracerouteParsedSchema, {
			target: '1.1.1.1',
			hops: [
				{
					ttl: 1,
					probes: [
						{ ip: '10.0.0.1', hostname: 'gw.example', rttMs: 1.5 },
						{ ip: '', rttMs: 0 }
					]
				},
				{
					ttl: 2,
					probes: [
						{ ip: '', rttMs: 0 },
						{
							ip: '51.10.36.60',
							rttMs: 4.657,
							asn: 8075,
							mplsLabels: [{ label: 23868, exp: 1, bottomOfStack: true, ttl: 1 }]
						},
						{ ip: '51.10.36.42', rttMs: 4.633, annotations: ['!H'] }
					]
				}
			]
		});
		const traceText = formatParsedAsAscii({ kind: 'traceroute', data: trace });
		expect(traceText).toContain('traceroute to 1.1.1.1');
		expect(traceText).toContain('gw.example (10.0.0.1)  1.5 ms  *');
		expect(traceText).toContain(
			' 2  *  51.10.36.60 [AS 8075] <MPLS:L=23868,E=1,S=1,T=1>  4.7 ms  51.10.36.42  4.6 ms !H'
		);
	});

	it('produces valid text and JSON Blobs for chunked path exports', async () => {
		const data = fromJson(Pb.BGPPathsSchema, {
			paths: Array.from({ length: 5005 }, (_, i) => ({
				best: i === 0,
				prefix: `10.${(i >> 8) & 255}.${i & 255}.0/24`,
				nexthop: '192.0.2.1',
				origin: 'igp',
				ageSeconds: '60'
			}))
		});

		const txtBlob = formatParsedAsAsciiBlob({ kind: 'bgp_paths', data });
		const txt = await txtBlob.text();
		expect(txt).toContain('5005 path(s)');

		const jsonBlob = formatParsedAsJsonBlob({ kind: 'bgp_paths', data });
		const parsedJson = JSON.parse(await jsonBlob.text()) as { paths: Array<{ prefix: string }> };
		expect(parsedJson.paths).toHaveLength(5005);
		expect(parsedJson.paths[0].prefix).toBe('10.0.0.0/24');
	});
});
