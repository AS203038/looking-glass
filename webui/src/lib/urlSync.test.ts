import { describe, expect, it } from 'vitest';
import { buildShareUrl, parseUrlState, readUrlState } from './urlSync';

describe('urlSync', () => {
	it('parses valid commands, router lists, and parameters from hash or legacy query strings', () => {
		expect(parseUrlState('#routers=ams-01,fra-01&cmd=bgp_route&param=1.1.1.0/24')).toEqual({
			routers: ['ams-01', 'fra-01'],
			cmd: 'bgp_route',
			param: '1.1.1.0/24'
		});
		expect(parseUrlState('?routers=ams-01,fra-01&cmd=bgp_route&param=1.1.1.0/24')).toEqual({
			routers: ['ams-01', 'fra-01'],
			cmd: 'bgp_route',
			param: '1.1.1.0/24'
		});
	});

	it('ignores unknown commands', () => {
		expect(parseUrlState('#cmd=drop_tables&param=x')).toEqual({
			routers: [],
			cmd: '',
			param: 'x'
		});
	});

	it('prefers hash parameters and falls back to legacy query parameters', () => {
		expect(
			readUrlState({
				hash: '#routers=ams-01&cmd=ping&param=1.1.1.1',
				search: '?routers=fra-01&cmd=traceroute&param=8.8.8.8'
			})
		).toEqual({
			routers: ['ams-01'],
			cmd: 'ping',
			param: '1.1.1.1'
		});

		expect(
			readUrlState({
				hash: '',
				search: '?routers=fra-01&cmd=traceroute&param=8.8.8.8'
			})
		).toEqual({
			routers: ['fra-01'],
			cmd: 'traceroute',
			param: '8.8.8.8'
		});
	});

	it('builds and clears shareable hash parameters cleanly', () => {
		const url = buildShareUrl('https://lg.example.net/', {
			routerNames: ['ams-01', 'fra-01'],
			cmd: 'ping',
			param: '192.0.2.1'
		});
		expect(url).toBe('https://lg.example.net/#routers=ams-01%2Cfra-01&cmd=ping&param=192.0.2.1');

		const cleared = buildShareUrl(url, { routerNames: [], cmd: '', param: '' });
		expect(cleared).toBe('https://lg.example.net/');
	});

	it('migrates legacy query parameters to hash while preserving unrelated query parameters', () => {
		const migrated = buildShareUrl(
			'https://lg.example.net/?foo=bar&routers=ams-01&cmd=ping&param=1.1.1.1',
			{
				routerNames: ['ams-01'],
				cmd: 'ping',
				param: '1.1.1.1'
			}
		);
		expect(migrated).toBe('https://lg.example.net/?foo=bar#routers=ams-01&cmd=ping&param=1.1.1.1');
	});
});
