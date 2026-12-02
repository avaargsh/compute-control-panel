/* Optional one-shot Linux probe; build against the NVIDIA-supplied nvml.h.
 * Only raw device observations are emitted. A nonzero exit invalidates stdout.
 */
#include <nvml.h>
#include <stdio.h>
#include <string.h>

static int failed(const char *operation, nvmlReturn_t result) {
    fprintf(stderr, "NVML %s failed: %d\n", operation, (int)result);
    return 1;
}

static int collect(void) {
    unsigned int count = 0;
    nvmlReturn_t rc = nvmlDeviceGetCount_v2(&count);
    if (rc != NVML_SUCCESS) return failed("count", rc);
    if (count == 0 || count > 4096) return 1;
    for (unsigned int i = 0; i < count; ++i) {
        nvmlDevice_t device = NULL;
        char uuid[NVML_DEVICE_UUID_BUFFER_SIZE] = {0};
        nvmlMemory_t memory = {0};
        nvmlUtilization_t utilization = {0};
        unsigned int temperature = 0;
        unsigned long long ecc = 0;
        rc = nvmlDeviceGetHandleByIndex_v2(i, &device);
        if (rc != NVML_SUCCESS) return failed("handle", rc);
        if (!device) return 1;
        rc = nvmlDeviceGetUUID(device, uuid, sizeof(uuid));
        if (rc != NVML_SUCCESS) return failed("UUID", rc);
        if (!memchr(uuid, '\0', sizeof(uuid)) || strlen(uuid) != 40 ||
            strncmp(uuid, "GPU-", 4) != 0 ||
            strspn(uuid + 4, "0123456789abcdefABCDEF-") != 36) return 1;
        rc = nvmlDeviceGetMemoryInfo(device, &memory);
        if (rc != NVML_SUCCESS) return failed("memory", rc);
        if (!memory.total || memory.used > memory.total) return 1;
        nvmlReturn_t tr = nvmlDeviceGetTemperature(device, NVML_TEMPERATURE_GPU, &temperature);
        if (tr != NVML_SUCCESS && tr != NVML_ERROR_NOT_SUPPORTED) return failed("temperature", tr);
        nvmlReturn_t er = nvmlDeviceGetTotalEccErrors(device, NVML_MEMORY_ERROR_TYPE_UNCORRECTED,
                                                       NVML_VOLATILE_ECC, &ecc);
        if (er != NVML_SUCCESS && er != NVML_ERROR_NOT_SUPPORTED) return failed("ECC", er);
        nvmlReturn_t ur = nvmlDeviceGetUtilizationRates(device, &utilization);
        if (ur != NVML_SUCCESS && ur != NVML_ERROR_NOT_SUPPORTED) return failed("utilization", ur);
        if (ur == NVML_SUCCESS && (utilization.gpu > 100 || utilization.memory > 100)) return 1;
        if (printf("%s,%llu,%llu,", uuid, memory.total, memory.used) < 0) return 1;
        if (tr == NVML_SUCCESS) { if (printf("%u,", temperature) < 0) return 1; }
        else if (fputs("N/A,", stdout) == EOF) return 1;
        if (er == NVML_SUCCESS) { if (printf("%llu,", ecc) < 0) return 1; }
        else if (fputs("N/A,", stdout) == EOF) return 1;
        if (ur == NVML_SUCCESS) {
            if (printf("%u,%u\n", utilization.gpu, utilization.memory) < 0) return 1;
        } else if (fputs("N/A,N/A\n", stdout) == EOF) return 1;
    }
    return fflush(stdout) == EOF;
}

int main(int argc, char **argv) {
    (void)argv;
    if (argc != 1) return 2;
    nvmlReturn_t rc = nvmlInit_v2();
    if (rc != NVML_SUCCESS) return failed("init", rc);
    int result = collect();
    rc = nvmlShutdown();
    if (rc != NVML_SUCCESS) return failed("shutdown", rc);
    return result;
}
