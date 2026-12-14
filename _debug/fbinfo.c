#include <linux/fb.h>
#include <sys/ioctl.h>
#include <fcntl.h>
#include <stdio.h>
#include <unistd.h>
#include <errno.h>
#include <string.h>
int main(void) {
  int fd = open("/dev/graphics/fb0", O_RDWR);
  if (fd < 0) { perror("open fb0"); return 1; }
  struct fb_var_screeninfo v = {0};
  struct fb_fix_screeninfo f = {0};
  if (ioctl(fd, FBIOGET_VSCREENINFO, &v)) { perror("GET_VSCREENINFO"); return 2; }
  if (ioctl(fd, FBIOGET_FSCREENINFO, &f)) { perror("GET_FSCREENINFO"); return 3; }
  printf("xres=%u yres=%u xvirt=%u yvirt=%u xoff=%u yoff=%u bpp=%u rotate=%u\n", v.xres,v.yres,v.xres_virtual,v.yres_virtual,v.xoffset,v.yoffset,v.bits_per_pixel,v.rotate);
  printf("red=%u/%u green=%u/%u blue=%u/%u alpha=%u/%u\n",v.red.offset,v.red.length,v.green.offset,v.green.length,v.blue.offset,v.blue.length,v.transp.offset,v.transp.length);
  printf("line_length=%u smem_len=%u visual=%u type=%u id=%.16s\n",f.line_length,f.smem_len,f.visual,f.type,f.id);
  close(fd);
  return 0;
}
