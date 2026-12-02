/* Minimal test-only declaration fixture, not the NVIDIA header or driver. */
#ifndef TEST_NVML_H
#define TEST_NVML_H
#define NVML_DEVICE_UUID_BUFFER_SIZE 80
#define NVML_TEMPERATURE_GPU 0
#define NVML_MEMORY_ERROR_TYPE_UNCORRECTED 1
#define NVML_VOLATILE_ECC 0
typedef enum {NVML_SUCCESS=0,NVML_ERROR_NOT_SUPPORTED=3,NVML_ERROR_GPU_IS_LOST=15} nvmlReturn_t;
typedef struct fake_device *nvmlDevice_t;
typedef struct {unsigned long long total,free,used;} nvmlMemory_t;
typedef struct {unsigned int gpu,memory;} nvmlUtilization_t;
nvmlReturn_t nvmlDeviceGetUtilizationRates(nvmlDevice_t,nvmlUtilization_t*);
nvmlReturn_t nvmlInit_v2(void);
nvmlReturn_t nvmlShutdown(void);
nvmlReturn_t nvmlDeviceGetCount_v2(unsigned int*);
nvmlReturn_t nvmlDeviceGetHandleByIndex_v2(unsigned int,nvmlDevice_t*);
nvmlReturn_t nvmlDeviceGetUUID(nvmlDevice_t,char*,unsigned int);
nvmlReturn_t nvmlDeviceGetMemoryInfo(nvmlDevice_t,nvmlMemory_t*);
nvmlReturn_t nvmlDeviceGetTemperature(nvmlDevice_t,int,unsigned int*);
nvmlReturn_t nvmlDeviceGetTotalEccErrors(nvmlDevice_t,int,int,unsigned long long*);
#endif
