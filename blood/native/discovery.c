#include <stdint.h>
#include <stddef.h>

static int64_t capped_bytes(uint64_t blocks, uint64_t size)
{
    const uint64_t limit = (uint64_t)1 << 62;
    if (size != 0 && blocks > limit / size) return (int64_t)limit;
    return (int64_t)(blocks * size);
}

#if defined(__APPLE__)
#include <stdlib.h>
#include <string.h>
#include <sys/mount.h>

/* Returns the mounted file systems, for the caller to free, or NULL when the list
 * cannot be read or changed while it was read. */
static struct statfs *mounted(int *count)
{
    int expected = getfsstat(NULL, 0, MNT_NOWAIT);
    if (expected < 0 || expected > 4096) return NULL;
    /* Leave room for drives attached between the two calls. */
    int slots = expected + 16;
    struct statfs *mounts = calloc((size_t)slots, sizeof(*mounts));
    if (!mounts) return NULL;
    *count = getfsstat(mounts, slots * (int)sizeof(*mounts), MNT_NOWAIT);
    if (*count < 0 || *count >= slots) {
        free(mounts);
        return NULL;
    }
    return mounts;
}

int64_t engine_discovery_locations(uint8_t *output, size_t capacity)
{
    int count = 0;
    struct statfs *mounts = mounted(&count);
    if (!mounts) return -1;

    int64_t result = -1;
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

/* Writes "MARK\0PATH\0\0" for the system volume and each drive that Finder
 * shows under /Volumes. The mark is 1 for an attached drive. */
int64_t engine_volumes(uint8_t *output, size_t capacity)
{
    int count = 0;
    struct statfs *mounts = mounted(&count);
    if (!mounts) return -1;

    int64_t result = -1;
    size_t used = 0;
    for (int index = 0; index < count; index++) {
        const char *path = mounts[index].f_mntonname;
        int attached = strncmp(path, "/Volumes/", 9) == 0;
        if (attached ? (mounts[index].f_flags & MNT_DONTBROWSE) != 0 : strcmp(path, "/") != 0) continue;
        size_t length = strlen(path);
        if (length + 4 > capacity - used) goto done;
        output[used++] = attached ? '1' : '0';
        output[used++] = 0;
        memcpy(output + used, path, length);
        used += length;
        output[used++] = 0;
        output[used++] = 0;
    }
    result = (int64_t)used;

done:
    free(mounts);
    return result;
}

int64_t engine_free_bytes(const uint8_t *path, size_t length)
{
    struct statfs info;
    if (length == 0 || path[length - 1] != 0 || statfs((const char *)path, &info) != 0) return -1;
    return capped_bytes((uint64_t)info.f_bavail, (uint64_t)info.f_bsize);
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

/* Writes "MARK\0PATH\0LABEL\0" for each fixed or removable drive. */
int64_t engine_volumes(uint8_t *output, size_t capacity)
{
    size_t used = 0;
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
        if (!append_wide(output, capacity, &used, kind == DRIVE_REMOVABLE ? L"1" : L"0")
            || !append_wide(output, capacity, &used, path)
            || !append_wide(output, capacity, &used, label)) return -1;
    }
    return (int64_t)used;
}

int64_t engine_free_bytes(const uint8_t *path, size_t length)
{
    wchar_t wide[32768];
    ULARGE_INTEGER available;
    if (length == 0 || path[length - 1] != 0
        || !MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, (const char *)path, -1, wide, 32768)
        || !GetDiskFreeSpaceExW(wide, &available, NULL, NULL)) return -1;
    return capped_bytes(available.QuadPart, 1);
}

#else
#include <sys/statvfs.h>

int64_t engine_discovery_locations(uint8_t *output, size_t capacity)
{
    (void)output;
    (void)capacity;
    return 0;
}

int64_t engine_volumes(uint8_t *output, size_t capacity)
{
    return engine_discovery_locations(output, capacity);
}

int64_t engine_free_bytes(const uint8_t *path, size_t length)
{
    struct statvfs info;
    if (length == 0 || path[length - 1] != 0 || statvfs((const char *)path, &info) != 0) return -1;
    return capped_bytes((uint64_t)info.f_bavail, (uint64_t)(info.f_frsize ? info.f_frsize : info.f_bsize));
}
#endif
