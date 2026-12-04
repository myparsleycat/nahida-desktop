import runpy
import sys
import tempfile
import unittest
from pathlib import Path
from types import ModuleType, SimpleNamespace
from unittest.mock import patch


AUDIT_SOURCE = (
    Path(__file__).resolve().parents[1]
    / "skills/blender-xxmi-workflows/references/xxmi_audits.py"
)


class SceneObject(dict):
    def __init__(self, name, mmd_type="NONE", **properties):
        super().__init__(properties)
        self.name = name
        self.mmd_type = mmd_type
        self.type = "EMPTY"
        self.parent = None


class XXMIAuditTests(unittest.TestCase):
    def setUp(self):
        self.scene = SimpleNamespace(name="Fixture", objects=[])
        self.blender = ModuleType("bpy")
        self.blender.context = SimpleNamespace(
            scene=self.scene,
            view_layer=SimpleNamespace(objects=SimpleNamespace(active=None)),
            selected_objects=[],
        )
        self.blender.data = SimpleNamespace(filepath="", images=[])
        self.blender.app = SimpleNamespace(version_string="fixture")
        self.blender.path = SimpleNamespace(abspath=lambda path, *, library: path)
        with patch.dict(sys.modules, {"bpy": self.blender}):
            self.audit = runpy.run_path(str(AUDIT_SOURCE))

    def test_pmx_source_classifies_mmd_markers(self):
        self.scene.objects = [
            SceneObject("Model", "ROOT"),
            SceneObject("Collider A", "RIGID_BODY"),
            SceneObject("Collider B", "RIGID"),
            SceneObject("Constraint", "JOINT"),
            SceneObject("Decoration", mmd_name="Decoration"),
        ]

        result = self.audit["pmx_source_audit"]()

        self.assertEqual([root["object"] for root in result["mmd_root_candidates"]], ["Model"])
        self.assertEqual(
            {item["object"]: item["class"] for item in result["physics_candidates"]},
            {
                "Collider A": "RIGID_BODY_CANDIDATE",
                "Collider B": "RIGID_BODY_CANDIDATE",
                "Constraint": "JOINT_CANDIDATE",
            },
        )

    def test_material_audit_counts_only_missing_external_files(self):
        with tempfile.TemporaryDirectory() as directory:
            existing = Path(directory) / "existing.png"
            existing.touch()
            missing = Path(directory) / "missing.png"
            self.blender.data.images = [
                SimpleNamespace(
                    name=name,
                    source=source,
                    filepath=str(path),
                    packed_file=packed,
                    library=None,
                    size=(1, 1),
                )
                for name, source, path, packed in (
                    ("external", "FILE", existing, None),
                    ("missing", "FILE", missing, None),
                    ("packed", "FILE", missing, object()),
                    ("generated", "GENERATED", "", None),
                )
            ]

            result = self.audit["material_uv_audit"]()

        self.assertEqual(result["missing_image_count"], 1)
        self.assertEqual(
            {
                image["name"]: (image["requires_external_file"], image["exists_on_disk"])
                for image in result["global_images"]
            },
            {"external": (True, True), "missing": (True, False), "packed": (False, True), "generated": (False, False)},
        )


if __name__ == "__main__":
    unittest.main()
