"""Fail-closed scanner policy regressions; no network/tools required."""
import json
import unittest
from scan import classify, json_stream, validate_coverage


class ScannerPolicy(unittest.TestCase):
    def test_absent_or_failed_output_is_not_pass(self):
        for data in ('', '{}', '{"error":{"message":"offline"}}', '{"config":{}} trailing'):
            with self.subTest(data=data), self.assertRaises((RuntimeError,ValueError)):
                json_stream(data)
        with self.assertRaises(RuntimeError):
            classify({})

    def test_pdf_mitigation_does_not_waive_any_high_or_critical(self):
        issue = {"VulnerabilityID":"CVE-2024-4367","PkgName":"pdfjs-dist","InstalledVersion":"3.11.174","Severity":"HIGH"}
        report = {"SchemaVersion":2,"Results":[{"Vulnerabilities":[issue]}]}
        self.assertEqual(len(classify(report)[1]),1)
        self.assertFalse(classify(report)[0][0]['risk_accepted'])
        for key,value in (("VulnerabilityID","CVE-NEW"),("PkgName","other"),("InstalledVersion","4.0"),("Severity","CRITICAL")):
            other = json.loads(json.dumps(report))
            other['Results'][0]['Vulnerabilities'][0][key] = value
            self.assertEqual(len(classify(other)[1]),1)
        other = json.loads(json.dumps(report))
        other['Results'][0]['Vulnerabilities'][0].update(VulnerabilityID="CVE-CRITICAL",Severity="CRITICAL")
        self.assertEqual(len(classify(other)[1]),1)

    def test_empty_or_partial_inventory_is_not_a_clean_scan(self):
        for source in ('browser','modules','image'):
            with self.subTest(source=source), self.assertRaises(RuntimeError):
                validate_coverage(source,{'SchemaVersion':2,'Results':[]})
        with self.assertRaises(RuntimeError):
            validate_coverage('browser',{'Results':[{'Type':'node-pkg','Packages':[{'Name':'lucide'}]}]})

    def test_unknown_findings_are_visible(self):
        findings, blocking = classify({"SchemaVersion":2,"Results":[{"Vulnerabilities":[{"VulnerabilityID":"OS-INFO","Severity":"UNKNOWN"}]}]})
        self.assertEqual(len(findings),1)
        self.assertEqual(blocking,[])


class GateSeparation(unittest.TestCase):
    def issue(self,name='example/test-tool',severity='HIGH'):
        return {'VulnerabilityID':'CVE-EXAMPLE','PkgName':name,'Severity':severity,'risk_accepted':False}

    def test_test_and_graph_only_findings_still_block_the_audit(self):
        from scan import split_modules, verdict
        live, test = split_modules([self.issue()],{'example/app':{}},{'example/test-tool':{}},{'example/test-tool':'v1'})
        self.assertEqual(live,[])
        self.assertEqual(test[0]['scope'],'compiled-tests')
        self.assertEqual(verdict(test,[])['status'],'FAIL')
        _, graph = split_modules([self.issue()],{}, {},{'example/test-tool':'v1'})
        self.assertEqual(graph[0]['scope'],'module-graph-only')
        self.assertEqual(verdict(graph,[])['status'],'FAIL')

    def test_runtime_or_unknown_module_cannot_hide_in_test_scope(self):
        from scan import split_modules, verdict
        live, test = split_modules([self.issue('example/runtime')],{'example/runtime':{}},{'example/runtime':{}},{'example/runtime':'v1'})
        self.assertEqual(test,[])
        self.assertEqual(verdict(live,[])['status'],'FAIL')
        with self.assertRaises(RuntimeError):
            split_modules([self.issue()],{}, {},{})

    def test_old_acceptance_cannot_make_pdf_or_reachable_findings_pass(self):
        from scan import verdict
        report={'SchemaVersion':2,'Results':[{'Vulnerabilities':[{'VulnerabilityID':'CVE-2024-4367','PkgName':'pdfjs-dist','InstalledVersion':'3.11.174','Severity':'HIGH'}]}]}
        findings,_=classify(report)
        self.assertEqual(verdict(findings,[])['status'],'FAIL')
        # Even a stale imported acceptance flag cannot bypass the new policy.
        findings[0]['risk_accepted']=True
        self.assertEqual(verdict(findings,[])['status'],'FAIL')
        self.assertEqual(verdict([], [{'osv':'GO-EXAMPLE'}])['status'],'FAIL')

    def test_complete_reports_evaluate_both_scopes_independently(self):
        from pathlib import Path
        import tempfile
        from scan import evaluate_reports
        pdf = {**self.issue('pdfjs-dist'), 'InstalledVersion':'3.11.174', 'VulnerabilityID':'CVE-2024-4367'}
        docker = {**self.issue('github.com/docker/docker'), 'InstalledVersion':'v28.5.2+incompatible'}
        def report(kind, packages, issues=()):
            return {'SchemaVersion':2, 'Results':[{'Type':kind, 'Packages':packages, 'Vulnerabilities':list(issues)}]}
        with tempfile.TemporaryDirectory(prefix='gce-gates-') as directory:
            output = Path(directory)
            graph = {'github.com/docker/docker':'v28.5.2+incompatible'}
            data = {
                'dependency-scope.json':{'runtime':{}, 'tests':{}, 'module_graph':graph},
                'browser-vulnerabilities.json':report('node-pkg',[{'Name':name} for name in ('pdfjs-dist','lucide','tailwindcss')],[pdf]),
                'modules-vulnerabilities.json':report('gobinary',[{'Name':name,'Version':version} for name,version in graph.items()],[docker]),
                'image-vulnerabilities.json':{'SchemaVersion':2,'Results':[{'Type':kind,'Packages':[{'Name':'example'}]} for kind in ('gobinary','debian')]},
            }
            for name, value in data.items():
                (output/name).write_text(json.dumps(value))
            for name in ('runtime','test'):
                (output/(name+'-govulncheck.jsonl')).write_text('{"config":{}}\n{"progress":{}}\n')
            _, _, gates = evaluate_reports(output)
            self.assertEqual(gates['runtime']['status'],'FAIL')
            self.assertEqual(gates['test']['status'],'FAIL')
            self.assertEqual(gates['runtime']['blocking'][0]['PkgName'],'pdfjs-dist')
            self.assertEqual(gates['test']['blocking'][0]['scope'],'module-graph-only')
            # Resolving the runtime issue must not turn the test audit green.
            data['browser-vulnerabilities.json']['Results'][0]['Vulnerabilities']=[]
            (output/'browser-vulnerabilities.json').write_text(json.dumps(data['browser-vulnerabilities.json']))
            _, _, gates = evaluate_reports(output)
            self.assertEqual(gates['runtime']['status'],'PASS')
            self.assertEqual(gates['test']['status'],'FAIL')


class ModuleInventory(unittest.TestCase):
    def test_graph_only_docker_is_included_offline_and_may_not_disappear(self):
        from scan import module_inventory, validate_module_coverage
        graph = {'example/app':'', 'example/runtime':'v1.0.0', 'github.com/docker/docker':'v28.5.2+incompatible'}
        sbom = module_inventory(graph,{'example/runtime':{}},{})
        docker = next(p for p in sbom['components'] if p['name']=='github.com/docker/docker')
        self.assertIn('%2B',docker['purl'])
        self.assertEqual(docker['properties'][0]['value'],'module-graph-only')
        with self.assertRaises(RuntimeError):
            validate_module_coverage({'Results':[{'Packages':[{'Name':'example/runtime','Version':'v1.0.0'}]}]},graph)
        validate_module_coverage({'Results':[{'Packages':[{'Name':name,'Version':version} for name,version in graph.items() if version]}]},graph)


class GoListArguments(unittest.TestCase):
    def test_json_flag_precedes_import_patterns(self):
        from unittest.mock import patch
        import scan
        def invoke(arguments, **_kwargs):
            self.assertLess(arguments.index('-json'),arguments.index('./cmd/app'))
            return json.dumps({'ImportPath':'example/app','Module':{'Path':'example/app'}})
        with patch.object(scan.subprocess,'check_output',side_effect=invoke):
            self.assertIn('example/app',scan.package_modules(['-deps','./cmd/app']))


class ResolvedSourceInventory(unittest.TestCase):
    def test_official_version_replacement_is_audited_at_actual_version(self):
        from scan import module_version, module_inventory
        module = {'Path':'example/library','Version':'v1.0.0',
                  'Replace':{'Path':'example/library','Version':'v1.0.1'}}
        graph = {module['Path']:module_version(module)}
        component = module_inventory(graph,{}, {})['components'][0]
        self.assertEqual(component['version'],'v1.0.1')
        self.assertEqual(component['purl'],'pkg:golang/example/library@v1.0.1')
        self.assertEqual(component['properties'][0]['value'],'module-graph-only')
        self.assertEqual(module_version({'Path':'example/main'}),'')
        self.assertEqual(module_version({'Path':'example/unchanged','Version':'v2.0.0'}),'v2.0.0')

    def test_local_cross_path_and_failed_replacements_cannot_masquerade_as_fixes(self):
        from scan import module_version
        for replacement in ({'Path':'../local'},
                            {'Path':'example/fork','Version':'v1.0.1'},
                            {'Path':'example/library','Version':'v1.0.1','Error':'unverified'}):
            with self.subTest(replacement=replacement), self.assertRaises(RuntimeError):
                module_version({'Path':'example/library','Version':'v1.0.0','Replace':replacement})
        with self.assertRaises(RuntimeError):
            module_version({'Path':'example/library','Version':'v1.0.0','Error':'incomplete'})

    def test_package_scope_preserved_for_replaced_runtime_code(self):
        from unittest.mock import patch
        import scan
        package={'ImportPath':'example/library/runtime',
                 'Module':{'Path':'example/library','Version':'v1.0.0',
                           'Replace':{'Path':'example/library','Version':'v1.0.1'}}}
        with patch.object(scan.subprocess,'check_output',return_value=json.dumps(package)):
            modules=scan.package_modules(['-deps','./cmd/app'])
        self.assertEqual(modules['example/library']['version'],'v1.0.1')
        self.assertEqual(modules['example/library']['packages'],['example/library/runtime'])
        live, test=scan.split_modules([{'PkgName':'example/library','Severity':'HIGH','risk_accepted':False}],modules,{}, {'example/library':'v1.0.1'})
        self.assertEqual(test,[])
        self.assertEqual(scan.verdict(live,[])['status'],'FAIL')


if __name__ == '__main__':
    unittest.main()
