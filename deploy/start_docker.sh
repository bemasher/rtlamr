echo 'apcupsd'

#mkdir /home/dxt/projects/rtlamr
rm -rf /home/dxt/projects/rtlamr
GIT_SSH_COMMAND='ssh -i ~/.ssh/azure_git -o IdentitiesOnly=yes' git clone dixith@vs-ssh.visualstudio.com:v3/dixith/IngenSoft/rtlamr /home/dxt/projects/rtlamr

docker build -f /home/dxt/projects/rtlamr/deploy/rtlamr.dockerfile -t rtlamr:latest /home/dxt/
docker compose -f /home/dxt/projects/rtlamr/deploy/compose.yml up rtlamr --detach --force-recreate
#docker exec -it rtlamr /bin/sh
docker logs rtlamr --follow
rtlamr -server=172.20.0.19:9019

docker logs rtlamr --follow

docker build -f /home/dxt/projects/rtlamr/deploy/rtltcp.dockerfile -t rtltcp:latest /home/dxt/
docker compose -f /home/dxt/projects/rtlamr/deploy/compose.yml up rtltcp --detach
docker logs rtltcp --follow


#docker run --rm -it --entrypoint /bin/sh rtlamr
docker run --rm -it --entrypoint /bin/sh rtltcp
#docker exec -it rtltcp apcaccess
#docker exec -it rtltcp /bin/sh
#docker exec -it rtlamr /bin/sh
docker run --name=test --rm -it --entrypoint /bin/sh alpine:latest
/etc/apcupsd/apcupsd.conf

docker run --rm -it --entrypoint /bin/sh alpine:3.18



nano /home/dxt/config/secret/rtlamr_mqtt_password.txt
nano /home/dxt/certs/MQTT.Client.rtlamr.crt
nano /home/dxt/certs/MQTT.Client.rtlamr.key