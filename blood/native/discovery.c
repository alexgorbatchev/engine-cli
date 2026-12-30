#include <stdint.h>
#include <stddef.h>

#if defined(__APPLE__)
#include <stdlib.h>
#include <string.h>
#include <sys/mount.h>

int64_t engine_discovery_locations(uint8_t *output, size_t capacity)
{
    int count = getfsstat(NULL, 0, MNT_NOWAIT);
    if (count < 0 || count > 4096) return -1;

    size_t slots = (size_t)count + 16;
    struct statfs *mounts = calloc(slots, sizeof(*mounts));
    if (!mounts) return -1;

    count = getfsstat(mounts, (int)(slots * sizeof(*mounts)), MNT_NOWAIT);
    int64_t result = -1;
    if (count < 0 || (size_t)count >= slots) goto done;

    size_t used = 0;
    for (int index = 0; index < count; index++) {
        if (!(mounts[index].f_flags & MNT_LOCAL)) continue;
        const char *path = mounts[index].f_mntonname;
        size_t length = strlen(path) + 1;
        if (length > capacity - used) goto done;
        memcpy(output + used, path, length);
        used += length;
    }
    result = (int64_t)used;

done:
    free(mounts);
    return result;
}

#elif defined(_WIN32)
#include <windows.h>
#include <shlobj.h>

static int append_wide(uint8_t *output, size_t capacity, size_t *used, const wchar_t *text)
{
    int length = WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, text, -1, NULL, 0, NULL, NULL);
    if (length <= 0 || (size_t)length > capacity - *used) return 0;
    if (!WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, text, -1,
                            (char *)output + *used, length, NULL, NULL)) return 0;
    *used += (size_t)length;
    return 1;
}

int64_t engine_discovery_locations(uint8_t *output, size_t capacity)
{
    static const GUID music_id = {0x4bd8d571, 0x6d19, 0x48d3, {0xbe, 0x97, 0x42, 0x22, 0x20, 0x08, 0x0e, 0x43}};
    size_t used = 0;
    wchar_t *music = NULL;
    HRESULT init = CoInitializeEx(NULL, COINIT_APARTMENTTHREADED);
    if (SUCCEEDED(init)) {
        SHGetKnownFolderPath(&music_id, KF_FLAG_DONT_VERIFY, NULL, &music);
        CoUninitialize();
    }
    int written = append_wide(output, capacity, &used, music ? music : L"");
    CoTaskMemFree(music);
    if (!written) return -1;

    DWORD drives = GetLogicalDrives();
    if (drives == 0) return -1;
    for (unsigned index = 0; index < 26; index++) {
        if (!(drives & (1ul << index))) continue;
        wchar_t path[] = {(wchar_t)(L'A' + index), L':', L'\\', L'\0'};
        UINT kind = GetDriveTypeW(path);
        if (kind != DRIVE_FIXED && kind != DRIVE_REMOVABLE) continue;
        wchar_t label[MAX_PATH + 1] = {0};
        if (!GetVolumeInformationW(path, label, MAX_PATH + 1, NULL, NULL, NULL, NULL, 0))
            label[0] = L'\0';
        if (!append_wide(output, capacity, &used, path)
            || !append_wide(output, capacity, &used, label)) return -1;
    }
    return (int64_t)used;
}

#else
int64_t engine_discovery_locations(uint8_t *output, size_t capacity)
{
    (void)output;
    (void)capacity;
    return 0;
}
#endif
