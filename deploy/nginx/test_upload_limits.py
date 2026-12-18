import re
import unittest
from pathlib import Path


class UploadLimitsTests(unittest.TestCase):
    def test_large_uploads_have_exact_locations_and_multipart_headroom(self):
        limits_mib = {
            "/api/v1/team-assets": 100,
            "/api/v1/media/references/upload": 200,
            "/api/v1/media/reference-clips": 512,
            "/api/v1/media/assets": 200,
        }
        for domain, default_mib, upstream in (
            ("mendao.chat", 64, "mendao_api"),
            ("faction168.online", 2, "shucode_api"),
        ):
            config = Path(__file__).with_name(domain + ".conf").read_text()
            api = config.split(f"server_name api.{domain};", 1)[1].split("\n}", 1)[0]
            self.assertIn(f"client_max_body_size {default_mib}m;", api.split("location ", 1)[0])
            for path, file_mib in limits_mib.items():
                with self.subTest(domain=domain, path=path):
                    locations = re.findall(r"location\s+=\s+" + re.escape(path) + r"\s*\{([^}]+)\}", api)
                    self.assertEqual(len(locations), 1)
                    self.assertIn(f"client_max_body_size {file_mib + 1}m;", locations[0])
                    self.assertIn(f"proxy_pass http://{upstream};", locations[0])
                    self.assertIn("proxy_request_buffering on;", locations[0])
                    self.assertIn("proxy-common.conf;", locations[0])


if __name__ == "__main__":
    unittest.main()
