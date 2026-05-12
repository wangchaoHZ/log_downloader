Deploy steps on ARM64 Linux gateway:

1. Copy files to gateway:

   scp -r dist/* root@DEVICE_IP:/home/work/log_downloader/

2. SSH into gateway:

   ssh root@DEVICE_IP

3. Add execute permission:

   chmod +x /home/work/log_downloader/log_downloader

4. Run manually:

   cd /home/work/log_downloader
   ./log_downloader

5. If using systemd service:

   cp /home/work/log_downloader/log_downloader.service /etc/systemd/system/log_downloader.service
   systemctl daemon-reload
   systemctl enable log_downloader.service
   systemctl restart log_downloader.service
   systemctl status log_downloader.service

6. View logs:

   journalctl -u log_downloader.service -f

7. Access web page:

   http://DEVICE_IP:9009
