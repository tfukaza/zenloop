"""Exercise acceptance-check failures without Docker or model credentials."""
import copy
import unittest

from toolworker_demo import verify_services


def deployed_services():
    policy = {
        'ReadonlyRootfs': True, 'Privileged': False, 'Memory': 268435456,
        'PidsLimit': 64, 'NanoCpus': 1000000000, 'CapDrop': ['ALL'],
        'SecurityOpt': ['no-new-privileges'], 'PortBindings': {},
    }
    services = []
    for name, role, networks in [('zenloop', 'app', ['tools', 'egress']), ('tool-worker', 'worker', ['tools'])]:
        services.append({
            'Id': role,
            'Config': {'Labels': {'com.docker.compose.service': name}, 'User': '65532:65532', 'Env': []},
            'HostConfig': copy.deepcopy(policy),
            'NetworkSettings': {'Networks': {network: {} for network in networks}},
            'Mounts': [{'Destination': '/run/secrets/' + file} for file in ['ca.pem', role+'-cert.pem', role+'-key.pem']],
        })
    services[1]['Mounts'].append({'Destination': '/workspace'})
    return services


class DeploymentEvidenceTests(unittest.TestCase):
    def test_accepts_two_restricted_services(self):
        app, worker = verify_services(deployed_services())
        self.assertEqual((app['Id'], worker['Id']), ('app', 'worker'))

    def test_rejects_application_key_granted_to_worker(self):
        services = deployed_services()
        services[1]['Mounts'].append({'Destination': '/run/secrets/app-key.pem'})
        with self.assertRaises(AssertionError):
            verify_services(services)

    def test_rejects_secret_environment_or_extra_network(self):
        for field in ('secret', 'network'):
            with self.subTest(field=field):
                services = deployed_services()
                if field == 'secret':
                    services[1]['Config']['Env'].append('ZENLOOP_APP_SECRET=sentinel')
                else:
                    services[1]['NetworkSettings']['Networks']['egress'] = {}
                with self.assertRaises(AssertionError):
                    verify_services(services)

    def test_rejects_missing_hardening(self):
        services = deployed_services()
        services[1]['HostConfig']['ReadonlyRootfs'] = False
        with self.assertRaises(AssertionError):
            verify_services(services)


if __name__ == '__main__':
    unittest.main()
