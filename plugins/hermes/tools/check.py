"""`check.py [--paseo PATH] <handle json>`: the headless.check command apa-headless declares (design §6.17). The kernel
runs it for dispatch records Hermes wrote that are still tracked; the exit code says whether the dispatch is still
running (see dispatch.check). Prints nothing."""
import importlib.util
import pathlib
import sys

spec = importlib.util.spec_from_file_location("apa_dispatch", pathlib.Path(__file__).resolve().parent / "dispatch.py")
dispatch = importlib.util.module_from_spec(spec)
spec.loader.exec_module(dispatch)

if __name__ == "__main__":
    args = sys.argv[1:]
    paseo = "paseo"
    if args[:1] == ["--paseo"] and len(args) > 1:
        paseo, args = args[1], args[2:]
    sys.exit(dispatch.check(args[0], paseo) if len(args) == 1 else dispatch.CHECK_UNKNOWN)
