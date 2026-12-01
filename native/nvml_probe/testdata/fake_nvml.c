#include "nvml.h"
#include <stdlib.h>
#include <string.h>
struct fake_device { int index; };
static struct fake_device devices[]={{0},{1}};
static int initialized;
static int mode(const char *v) {const char *s=getenv("CCP_NVML_FIXTURE_MODE");return s && strcmp(s,v)==0;}
nvmlReturn_t nvmlInit_v2(void){if(mode("init-fail"))return NVML_ERROR_GPU_IS_LOST;initialized=1;return NVML_SUCCESS;}
nvmlReturn_t nvmlShutdown(void){if(!initialized||mode("shutdown-fail"))return NVML_ERROR_GPU_IS_LOST;initialized=0;return NVML_SUCCESS;}
nvmlReturn_t nvmlDeviceGetCount_v2(unsigned int *n){if(!initialized)return NVML_ERROR_GPU_IS_LOST;*n=mode("none")?0:mode("too-many")?4097:mode("late-fail")?2:1;return NVML_SUCCESS;}
nvmlReturn_t nvmlDeviceGetHandleByIndex_v2(unsigned int i,nvmlDevice_t *d){if(i>1)return NVML_ERROR_GPU_IS_LOST;*d=&devices[i];return NVML_SUCCESS;}
nvmlReturn_t nvmlDeviceGetUUID(nvmlDevice_t d,char *u,unsigned int n){(void)d;const char *v="GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb";if(n<=strlen(v))return NVML_ERROR_GPU_IS_LOST;memcpy(u,v,strlen(v)+1);return NVML_SUCCESS;}
nvmlReturn_t nvmlDeviceGetMemoryInfo(nvmlDevice_t d,nvmlMemory_t *m){if(d->index==1||mode("memory-fail"))return NVML_ERROR_GPU_IS_LOST;m->total=8589934592ULL;m->used=1048576;m->free=m->total-m->used;return NVML_SUCCESS;}
nvmlReturn_t nvmlDeviceGetTemperature(nvmlDevice_t d,int sensor,unsigned int *v){(void)d;if(sensor!=NVML_TEMPERATURE_GPU||mode("temp-fail"))return NVML_ERROR_GPU_IS_LOST;if(mode("unsupported"))return NVML_ERROR_NOT_SUPPORTED;*v=42;return NVML_SUCCESS;}
nvmlReturn_t nvmlDeviceGetTotalEccErrors(nvmlDevice_t d,int type,int counter,unsigned long long *v){(void)d;if(type!=NVML_MEMORY_ERROR_TYPE_UNCORRECTED||counter!=NVML_VOLATILE_ECC||mode("ecc-fail"))return NVML_ERROR_GPU_IS_LOST;if(mode("unsupported"))return NVML_ERROR_NOT_SUPPORTED;*v=0;return NVML_SUCCESS;}
