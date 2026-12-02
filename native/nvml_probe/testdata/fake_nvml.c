#include "nvml.h"
#include <stdlib.h>
#include <string.h>
struct fake_device { int index; };
static struct fake_device devices[]={{0},{1}};
static int initialized;
static int mode(const char *v) {const char *s=getenv("CCP_NVML_FIXTURE_MODE");return s && strcmp(s,v)==0;}
nvmlReturn_t nvmlInit_v2(void){if(mode("init-fail"))return NVML_ERROR_GPU_IS_LOST;initialized=1;return NVML_SUCCESS;}
nvmlReturn_t nvmlShutdown(void){if(!initialized||mode("shutdown-fail"))return NVML_ERROR_GPU_IS_LOST;initialized=0;return NVML_SUCCESS;}
nvmlReturn_t nvmlDeviceGetCount_v2(unsigned int *n){if(!initialized)return NVML_ERROR_GPU_IS_LOST;*n=mode("none")?0:mode("too-many")?4097:(mode("late-fail")||mode("util-late-fail")||mode("mixed"))?2:1;return NVML_SUCCESS;}
nvmlReturn_t nvmlDeviceGetHandleByIndex_v2(unsigned int i,nvmlDevice_t *d){if(i>1)return NVML_ERROR_GPU_IS_LOST;*d=&devices[i];return NVML_SUCCESS;}
nvmlReturn_t nvmlDeviceGetUUID(nvmlDevice_t d,char *u,unsigned int n){const char *v=d->index==1?"GPU-aaaaaaaa-0000-1111-2222-cccccccccccc":"GPU-aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb";if(n<=strlen(v))return NVML_ERROR_GPU_IS_LOST;memcpy(u,v,strlen(v)+1);return NVML_SUCCESS;}
nvmlReturn_t nvmlDeviceGetMemoryInfo(nvmlDevice_t d,nvmlMemory_t *m){if((d->index==1&&mode("late-fail"))||mode("memory-fail"))return NVML_ERROR_GPU_IS_LOST;m->total=8589934592ULL;m->used=(d->index==1&&mode("mixed"))?0:1048576;m->free=m->total-m->used;return NVML_SUCCESS;}
nvmlReturn_t nvmlDeviceGetTemperature(nvmlDevice_t d,int sensor,unsigned int *v){if(sensor!=NVML_TEMPERATURE_GPU||mode("temp-fail"))return NVML_ERROR_GPU_IS_LOST;if(mode("unsupported"))return NVML_ERROR_NOT_SUPPORTED;*v=(d->index==1&&mode("mixed"))?0:42;return NVML_SUCCESS;}
nvmlReturn_t nvmlDeviceGetTotalEccErrors(nvmlDevice_t d,int type,int counter,unsigned long long *v){if(type!=NVML_MEMORY_ERROR_TYPE_UNCORRECTED||counter!=NVML_VOLATILE_ECC||mode("ecc-fail"))return NVML_ERROR_GPU_IS_LOST;if(mode("unsupported"))return NVML_ERROR_NOT_SUPPORTED;*v=(d->index==1&&mode("mixed"))?5:0;return NVML_SUCCESS;}
nvmlReturn_t nvmlDeviceGetUtilizationRates(nvmlDevice_t d,nvmlUtilization_t *v){
    if(mode("util-fail")||(d->index==1&&mode("util-late-fail")))return NVML_ERROR_GPU_IS_LOST;
    if(mode("unsupported")||mode("util-unsupported")||(d->index==1&&mode("mixed")))return NVML_ERROR_NOT_SUPPORTED;
    v->gpu=mode("util-idle")?0:mode("util-boundary")?100:mode("util-gpu-invalid")?101:67;
    v->memory=mode("util-idle")?0:mode("util-boundary")?100:mode("util-memory-invalid")?101:23;
    return NVML_SUCCESS;
}
