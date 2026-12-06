#define _GNU_SOURCE
#include <Python.h>
#include <dlfcn.h>
#include <errno.h>
#include <limits.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static int dir_in_ld_path(const char *ld, const char *dir) {
    if (!ld || !*ld) return 0;
    size_t dlen = strlen(dir);
    const char *p = ld;
    while (*p) {
        const char *colon = strchr(p, ':');
        size_t len = colon ? (size_t)(colon - p) : strlen(p);
        if (len == dlen && strncmp(p, dir, dlen) == 0) return 1;
        if (!colon) break;
        p = colon + 1;
    }
    return 0;
}

static const char *resolve_runtime_zip(const char *env_key, const char *fallback_name, char *buf, size_t bufsz) {
    const char *v = getenv(env_key);
    if (v && *v) return v;
    const char *home = getenv("HOME");
    if (home && *home) {
        snprintf(buf, bufsz, "%s/runtime/%s", home, fallback_name);
        return buf;
    }
    return NULL;
}

int main(int argc, char **argv) {
    char self_exe[PATH_MAX];
    ssize_t n = readlink("/proc/self/exe", self_exe, sizeof(self_exe) - 1);
    if (n <= 0) {
        fprintf(stderr, "libytdlp: readlink(/proc/self/exe) failed: %s\n", strerror(errno));
        return 127;
    }
    self_exe[n] = '\0';

    char self_dir[PATH_MAX];
    snprintf(self_dir, sizeof(self_dir), "%s", self_exe);
    char *slash = strrchr(self_dir, '/');
    if (!slash) {
        fprintf(stderr, "libytdlp: unexpected exe path %s\n", self_exe);
        return 127;
    }
    *slash = '\0';

    // Ensure Bionic linker sees nativeLibraryDir on API 21-23 when resolving dlopen dependencies.
    const char *ld = getenv("LD_LIBRARY_PATH");
    if (!dir_in_ld_path(ld, self_dir) && !getenv("FETCHIT_YTDLP_REEXEC")) {
        char new_ld[PATH_MAX * 2];
        if (ld && *ld) {
            snprintf(new_ld, sizeof(new_ld), "%s:%s", self_dir, ld);
        } else {
            snprintf(new_ld, sizeof(new_ld), "%s", self_dir);
        }
        setenv("LD_LIBRARY_PATH", new_ld, 1);
        setenv("FETCHIT_YTDLP_REEXEC", "1", 1);
        execv(self_exe, argv);
        fprintf(stderr, "libytdlp: re-exec failed: %s\n", strerror(errno));
        return 127;
    }

    char stdlib_buf[PATH_MAX], ytdlp_buf[PATH_MAX];
    const char *stdlib_zip = resolve_runtime_zip("FETCHIT_PY_STDLIB", "python-stdlib.zip", stdlib_buf, sizeof(stdlib_buf));
    const char *ytdlp_zip = resolve_runtime_zip("FETCHIT_YTDLP_ZIP", "yt-dlp.zip", ytdlp_buf, sizeof(ytdlp_buf));
    if (!stdlib_zip || !ytdlp_zip || access(stdlib_zip, R_OK) != 0 || access(ytdlp_zip, R_OK) != 0) {
        fprintf(stderr, "libytdlp: missing runtime archive(s): stdlib=%s ytdlp=%s\n",
                stdlib_zip ? stdlib_zip : "(null)", ytdlp_zip ? ytdlp_zip : "(null)");
        return 127;
    }

    char py_lib_path[PATH_MAX];
    snprintf(py_lib_path, sizeof(py_lib_path), "%s/libpython3.11.so", self_dir);
    void *py_lib = dlopen(py_lib_path, RTLD_NOW | RTLD_GLOBAL);
    if (!py_lib) {
        fprintf(stderr, "libytdlp: dlopen(%s) failed: %s\n", py_lib_path, dlerror());
        return 127;
    }

    typedef int (*fn_init_tab_t)(const char *, PyObject *(*)(void));
    typedef void (*fn_cfg_init_t)(PyConfig *);
    typedef void (*fn_cfg_clear_t)(PyConfig *);
    typedef PyStatus (*fn_cfg_set_bytes_str_t)(PyConfig *, wchar_t **, const char *);
    typedef PyStatus (*fn_cfg_set_bytes_argv_t)(PyConfig *, int, char * const *);
    typedef PyStatus (*fn_wsl_append_t)(PyWideStringList *, const wchar_t *);
    typedef PyStatus (*fn_py_init_cfg_t)(const PyConfig *);
    typedef int (*fn_status_exc_t)(PyStatus);
    typedef wchar_t *(*fn_decode_locale_t)(const char *, size_t *);
    typedef void (*fn_mem_raw_free_t)(void *);
    typedef int (*fn_run_simple_t)(const char *);
    typedef int (*fn_py_finalize_ex_t)(void);

    fn_init_tab_t p_AppendInittab = (fn_init_tab_t)dlsym(py_lib, "PyImport_AppendInittab");
    fn_cfg_init_t p_Config_InitIsolated = (fn_cfg_init_t)dlsym(py_lib, "PyConfig_InitIsolatedConfig");
    fn_cfg_clear_t p_Config_Clear = (fn_cfg_clear_t)dlsym(py_lib, "PyConfig_Clear");
    fn_cfg_set_bytes_str_t p_Config_SetBytesString = (fn_cfg_set_bytes_str_t)dlsym(py_lib, "PyConfig_SetBytesString");
    fn_cfg_set_bytes_argv_t p_Config_SetBytesArgv = (fn_cfg_set_bytes_argv_t)dlsym(py_lib, "PyConfig_SetBytesArgv");
    fn_wsl_append_t p_WideStringList_Append = (fn_wsl_append_t)dlsym(py_lib, "PyWideStringList_Append");
    fn_py_init_cfg_t p_InitializeFromConfig = (fn_py_init_cfg_t)dlsym(py_lib, "Py_InitializeFromConfig");
    fn_status_exc_t p_Status_Exception = (fn_status_exc_t)dlsym(py_lib, "PyStatus_Exception");
    fn_decode_locale_t p_DecodeLocale = (fn_decode_locale_t)dlsym(py_lib, "Py_DecodeLocale");
    fn_mem_raw_free_t p_Mem_RawFree = (fn_mem_raw_free_t)dlsym(py_lib, "PyMem_RawFree");
    fn_run_simple_t p_Run_SimpleString = (fn_run_simple_t)dlsym(py_lib, "PyRun_SimpleString");
    fn_py_finalize_ex_t p_FinalizeEx = (fn_py_finalize_ex_t)dlsym(py_lib, "Py_FinalizeEx");

    if (!p_AppendInittab || !p_Config_InitIsolated || !p_Config_Clear ||
        !p_Config_SetBytesString || !p_Config_SetBytesArgv || !p_WideStringList_Append ||
        !p_InitializeFromConfig || !p_Status_Exception || !p_DecodeLocale ||
        !p_Mem_RawFree || !p_Run_SimpleString || !p_FinalizeEx) {
        fprintf(stderr, "libytdlp: missing Python C-API symbols in %s\n", py_lib_path);
        return 127;
    }

    // Pre-register zlib before Py_InitializeFromConfig so zipimport can decompress zipped stdlib/yt-dlp.
    char zlib_path[PATH_MAX];
    snprintf(zlib_path, sizeof(zlib_path), "%s/libpy_zlib.so", self_dir);
    void *zlib_handle = dlopen(zlib_path, RTLD_NOW);
    if (zlib_handle) {
        PyObject *(*init_zlib)(void) = (PyObject *(*)(void))dlsym(zlib_handle, "PyInit_zlib");
        if (init_zlib) {
            p_AppendInittab("zlib", init_zlib);
        }
    }

    setenv("FETCHIT_NATIVE_DIR", self_dir, 1);
    setenv("FETCHIT_YTDLP_ZIP_ACTUAL", ytdlp_zip, 1);

    PyConfig cfg;
    p_Config_InitIsolated(&cfg);
    cfg.use_environment = 1;
    cfg.site_import = 0;
    cfg.write_bytecode = 0;
    cfg.module_search_paths_set = 1;

    PyStatus st = p_Config_SetBytesString(&cfg, &cfg.executable, self_exe);
    if (p_Status_Exception(st)) {
        p_Config_Clear(&cfg);
        return 1;
    }

    wchar_t *w_stdlib = p_DecodeLocale(stdlib_zip, NULL);
    wchar_t *w_ytdlp = p_DecodeLocale(ytdlp_zip, NULL);
    if (!w_stdlib || !w_ytdlp) {
        p_Config_Clear(&cfg);
        return 1;
    }
    p_WideStringList_Append(&cfg.module_search_paths, w_stdlib);
    p_WideStringList_Append(&cfg.module_search_paths, w_ytdlp);
    p_Mem_RawFree(w_stdlib);
    p_Mem_RawFree(w_ytdlp);

    st = p_Config_SetBytesArgv(&cfg, argc, argv);
    if (p_Status_Exception(st)) {
        p_Config_Clear(&cfg);
        return 1;
    }

    st = p_InitializeFromConfig(&cfg);
    p_Config_Clear(&cfg);
    if (p_Status_Exception(st)) {
        fprintf(stderr, "libytdlp: Py_InitializeFromConfig failed\n");
        return 1;
    }

    const char *bootstrap =
        "import importlib.machinery, importlib.util, os, runpy, sys, types\n"
        "_nd = os.environ['FETCHIT_NATIVE_DIR']\n"
        "class _NativeDynloadFinder:\n"
        "    @classmethod\n"
        "    def find_spec(cls, fullname, path=None, target=None):\n"
        "        if '.' in fullname:\n"
        "            return None\n"
        "        cand = os.path.join(_nd, f'libpy_{fullname}.so')\n"
        "        if os.path.isfile(cand):\n"
        "            loader = importlib.machinery.ExtensionFileLoader(fullname, cand)\n"
        "            return importlib.util.spec_from_loader(fullname, loader, origin=cand)\n"
        "        return None\n"
        "sys.meta_path.insert(0, _NativeDynloadFinder)\n"
        "_ca = os.environ.get('SSL_CERT_FILE', '').strip()\n"
        "if _ca and os.path.isfile(_ca):\n"
        "    _certifi = types.ModuleType('certifi')\n"
        "    _certifi.where = lambda: _ca\n"
        "    sys.modules['certifi'] = _certifi\n"
        "_exit_code = 0\n"
        "try:\n"
        "    runpy.run_path(os.environ['FETCHIT_YTDLP_ZIP_ACTUAL'], run_name='__main__')\n"
        "except SystemExit as _e:\n"
        "    if isinstance(_e.code, int):\n"
        "        _exit_code = _e.code\n"
        "    elif _e.code is not None:\n"
        "        sys.stderr.write(str(_e.code) + '\\n')\n"
        "        _exit_code = 1\n"
        "sys.stdout.flush()\n"
        "sys.stderr.flush()\n"
        "os._exit(_exit_code)\n";

    int rc = p_Run_SimpleString(bootstrap);
    p_FinalizeEx();
    return rc == 0 ? 0 : 1;
}
